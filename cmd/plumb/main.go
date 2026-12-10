// Plumb is the BitsAndBricks Platform bot: it posts Oak alerts to Discord
// with an Ack button, answers read-only slash commands, and serves the
// public status page.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // the image has no zoneinfo

	"github.com/bwmarrin/discordgo"

	"github.com/bitsandbricks-ch/plumb/internal/admin"
	"github.com/bitsandbricks-ch/plumb/internal/alertmanager"
	"github.com/bitsandbricks-ch/plumb/internal/audit"
	"github.com/bitsandbricks-ch/plumb/internal/config"
	"github.com/bitsandbricks-ch/plumb/internal/discord"
	"github.com/bitsandbricks-ch/plumb/internal/prom"
	"github.com/bitsandbricks-ch/plumb/internal/statuspage"
	"github.com/bitsandbricks-ch/plumb/internal/web"
)

var version = "dev"

func main() {
	// Audit lines also go to an in-memory ring for the admin panel.
	auditLog := audit.NewRing(500)
	log := slog.New(audit.NewHandler(slog.NewJSONHandler(os.Stdout, nil), auditLog))
	if err := run(log, auditLog); err != nil {
		log.Error("plumb stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, auditLog *audit.Ring) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	if cfg.WebhookTokenGenerated {
		log.Warn("PLUMB_WEBHOOK_TOKEN is not set: using a random token, so Alertmanager webhooks are refused until you set one")
	}
	loc, _ := time.LoadLocation(cfg.TimeZone)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	session, err := discordgo.New("Bot " + cfg.DiscordToken)
	if err != nil {
		return err
	}
	am := alertmanager.NewClient(cfg.AlertmanagerURL)
	metrics := prom.NewClient(cfg.MetricsURL)
	bot := discord.New(session, discord.Options{
		GuildID: cfg.GuildID, AlertChannelID: cfg.AlertChannelID, PlatformRoleID: cfg.PlatformRoleID,
		PingOnCritical: cfg.PingOnCritical, GrafanaURL: cfg.GrafanaURL,
		AlertsURL: cfg.AlertsURL, StatusURL: cfg.StatusURL(),
		NoticeChannelID: cfg.NoticeChannel, Location: loc,
	}, am, metrics, log)
	bot.Attach(session)
	if err := session.Open(); err != nil {
		return err
	}
	defer session.Close()

	var checker *statuspage.Checker
	if len(cfg.StatusServices) > 0 || cfg.Discovery {
		var static []statuspage.Target
		for i, s := range cfg.StatusServices {
			// Order as listed; discovered apps (order 100 by default) follow.
			static = append(static, statuspage.Target{Name: s.Name, URL: s.URL, Group: "Apps", Order: i})
		}
		opt := statuspage.Options{
			Title: cfg.StatusTitle, Host: cfg.StatusHost, HomeURL: cfg.StatusHomeURL, DiscordURL: cfg.StatusDiscordURL, Slow: cfg.StatusSlow, Location: loc,
			NoticesFile: cfg.NoticesFile, NoticeFeed: bot.Notices, History: metrics, Log: log,
		}
		if cfg.Discovery {
			d, err := statuspage.InClusterDiscoverer()
			if err != nil {
				return err
			}
			opt.Discover = d.Discover
		}
		checker = statuspage.NewChecker(static, opt)
		cluster := statuspage.Cluster{Q: metrics, AM: am}
		checker.AddComponent(statuspage.Component{Name: "Kubernetes cluster", Check: cluster.Check})
		checker.AddComponent(statuspage.Component{Name: "Kubernetes control plane", Check: cluster.ControlPlane})
		for _, w := range cfg.StatusPlatform {
			checker.AddComponent(statuspage.Component{Name: w.Name, Check: cluster.Workload(w.Namespace, w.Pattern)})
		}
		checker.AddComponent(statuspage.Component{Name: "Discord bot", Check: func(context.Context) statuspage.State {
			if bot.Ready() {
				return statuspage.Up
			}
			return statuspage.Down
		}})
		if cfg.StatusClusterStats {
			checker.SetStats(cluster.Stats)
		}
		bot.OnNotice = func() {
			// Discord needs a moment before the new message shows in history.
			time.Sleep(2 * time.Second)
			checker.RefreshNotices(ctx)
		}
		go checker.Run(ctx, cfg.StatusInterval)
	} else {
		log.Info("no status services configured, status page disabled")
	}

	var metricsHandler http.Handler
	if checker != nil {
		metricsHandler = checker.MetricsHandler()
	}
	servers := []*http.Server{{
		Addr:              cfg.ListenAddr,
		Handler:           web.Handler(cfg.WebhookToken, bot.HandleAlerts, bot.Ready, metricsHandler, log),
		ReadHeaderTimeout: 5 * time.Second,
	}}
	if checker != nil {
		servers = append(servers, &http.Server{
			Addr: cfg.StatusAddr, Handler: checker.Handler(),
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second,
		})
	}
	if cfg.Admin.Enabled() {
		servers = append(servers, &http.Server{
			Addr: cfg.Admin.Addr, Handler: adminPanel(cfg, bot, am, metrics, checker, auditLog, log),
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second,
		})
	}

	errc := make(chan error, len(servers))
	for _, s := range servers {
		go func() {
			if err := s.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}
	log.Info("plumb started", "version", version, "listen", cfg.ListenAddr, "status", cfg.StatusAddr, "admin", cfg.Admin.Enabled())

	select {
	case <-ctx.Done():
	case err := <-errc:
		return err
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(shutdown)
	}
	return nil
}

// adminPanel wires the read-only admin panel to what Plumb already reads.
func adminPanel(cfg config.Config, bot *discord.Bot, am *alertmanager.Client, metrics *prom.Client,
	checker *statuspage.Checker, auditLog *audit.Ring, log *slog.Logger) http.Handler {
	auth := admin.NewAuth(admin.AuthConfig{
		Issuer: cfg.Admin.Issuer, ClientID: cfg.Admin.ClientID, ClientSecret: cfg.Admin.ClientSecret,
		RedirectURL:  cfg.Admin.URL + "/auth/callback",
		ViewerGroups: cfg.Admin.ViewerGroups, OperatorGroups: cfg.Admin.OperatorGroups,
	}, nil, log)
	src := admin.Sources{
		Alerts: am.AllAlerts, Silences: am.Silences,
		DiscordNotices: func(ctx context.Context) ([]admin.DiscordNotice, error) {
			msgs, err := bot.NoticeMessages(ctx)
			var out []admin.DiscordNotice
			for _, m := range msgs {
				out = append(out, admin.DiscordNotice{ID: m.ID, Notice: m.Notice})
			}
			return out, err
		},
		DiscordReady: bot.Ready, LastWebhook: bot.LastWebhook,
		MetricsPing: func(ctx context.Context) error {
			_, err := metrics.Query(ctx, "vector(1)")
			return err
		},
		Audit: auditLog.Entries,
		// Only reached when PLUMB_ADMIN_ACK is on, and only by operators.
		CreateSilence: am.CreateSilence,
		// Only reached when PLUMB_ADMIN_NOTICES is on, and only by operators.
		PostNotice: func(ctx context.Context, f admin.NoticeForm, by string) (statuspage.Notice, error) {
			n, err := bot.BuildNotice(discord.NoticeInput{Kind: f.Kind, Title: f.Title, Details: f.Details,
				Services: f.Services, Start: f.Start, Duration: f.Duration})
			if err != nil {
				return n, err
			}
			return n, bot.PostNotice(ctx, n, by)
		},
		ResolveNotice: bot.ResolveNotice,
	}
	if cfg.NoticesFile != "" {
		src.FileNotices = func() ([]statuspage.Notice, error) { return statuspage.LoadNotices(cfg.NoticesFile) }
	}
	if checker != nil {
		static := map[string]bool{}
		for _, s := range cfg.StatusServices {
			static[s.Name] = true
		}
		src.Services = func() []admin.Service {
			var out []admin.Service
			for _, t := range checker.Targets() {
				from := "IngressRoute label"
				if static[t.Name] {
					from = "setting"
				}
				out = append(out, admin.Service{Name: t.Name, Group: t.Group, URL: t.URL, Source: from})
			}
			return out
		}
	}
	loc, _ := time.LoadLocation(cfg.TimeZone)
	return admin.New(auth, src, admin.Options{URL: cfg.Admin.URL, StatusURL: cfg.StatusURL(), Location: loc, Log: log, Ack: cfg.Admin.Ack, Notices: cfg.Admin.Notices}).Handler()
}
