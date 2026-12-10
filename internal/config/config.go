// Package config reads Plumb's settings from environment variables.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Service is one public app shown on the status page.
type Service struct {
	Name string
	URL  string
}

// Config holds every setting Plumb needs.
type Config struct {
	DiscordToken   string
	GuildID        string
	AlertChannelID string
	PlatformRoleID string
	PingOnCritical bool

	AlertmanagerURL string
	MetricsURL      string
	GrafanaURL      string
	// AlertsURL is linked from every alert message (an "Alerts" button),
	// usually the Alertmanager or vmalert UI. Optional.
	AlertsURL string

	// Internal listener: Alertmanager webhook and health checks. Never exposed publicly.
	ListenAddr   string
	WebhookToken string
	// WebhookTokenGenerated is true when no token was set and Plumb made a
	// random one, so the webhook rejects every call until one is set.
	WebhookTokenGenerated bool

	// Public listener: only the status page.
	StatusAddr         string
	StatusTitle        string
	StatusServices     []Service
	StatusPlatform     []Workload // extra "Platform" rows: workload readiness from kube-state-metrics
	StatusInterval     time.Duration
	StatusSlow         time.Duration
	StatusHost         string // shown in the page's title bar
	StatusHomeURL      string // optional footer link
	StatusDiscordURL   string // optional Discord invite on the status page
	StatusClusterStats bool   // public node, pod, CPU and memory percentages
	NoticesFile        string // git-managed notices (ConfigMap), optional
	Discovery          bool   // list opted-in IngressRoutes
	NoticeChannel      string // Discord channel for /notice; empty = alert channel
	TimeZone           string

	// Admin panel: its own listener, mesh-only, sign-in through OIDC. Off
	// unless the OIDC settings are given.
	Admin Admin
}

// Admin configures the admin panel.
type Admin struct {
	Addr           string // listener, never routed publicly
	URL            string // the panel's own https URL, for the OIDC redirect
	Issuer         string // OIDC issuer URL (authentik: .../application/o/<slug>/)
	ClientID       string
	ClientSecret   string
	ViewerGroups   []string // IdP groups that may see the panel
	OperatorGroups []string // IdP groups that may also use its buttons; empty = nobody
	Ack            bool     // operators may Ack alerts in the panel (a write, off by default)
	Notices        bool     // operators may post and resolve notices in the panel (a write, off by default)
}

// Enabled reports whether the admin panel should start.
func (a Admin) Enabled() bool { return a.Issuer != "" }

// FromEnv loads the config. Secrets may be given directly or as *_FILE paths.
func FromEnv() (Config, error) {
	c := Config{
		GuildID:          os.Getenv("PLUMB_GUILD_ID"),
		AlertChannelID:   os.Getenv("PLUMB_ALERT_CHANNEL_ID"),
		PlatformRoleID:   os.Getenv("PLUMB_PLATFORM_ROLE_ID"),
		AlertmanagerURL:  env("PLUMB_ALERTMANAGER_URL", "http://alertmanager.operations.svc.cluster.local:9093"),
		MetricsURL:       env("PLUMB_METRICS_URL", "http://victoriametrics.platform.svc.cluster.local:8428"),
		GrafanaURL:       os.Getenv("PLUMB_GRAFANA_URL"),
		AlertsURL:        os.Getenv("PLUMB_ALERTS_URL"),
		ListenAddr:       env("PLUMB_LISTEN_ADDR", ":8080"),
		StatusAddr:       env("PLUMB_STATUS_ADDR", ":8081"),
		StatusTitle:      env("PLUMB_STATUS_TITLE", "BitsAndBricks status"),
		StatusHost:       os.Getenv("PLUMB_STATUS_HOST"),
		StatusHomeURL:    os.Getenv("PLUMB_STATUS_HOME_URL"),
		StatusDiscordURL: os.Getenv("PLUMB_STATUS_DISCORD_URL"),
		NoticesFile:      os.Getenv("PLUMB_NOTICES_FILE"),
		NoticeChannel:    os.Getenv("PLUMB_NOTICE_CHANNEL_ID"),
		TimeZone:         env("PLUMB_TIMEZONE", "Europe/Zurich"),
	}
	var err error
	if c.DiscordToken, err = secret("PLUMB_DISCORD_TOKEN"); err != nil {
		return c, err
	}
	if c.WebhookToken, err = secret("PLUMB_WEBHOOK_TOKEN"); err != nil {
		return c, err
	}
	if c.WebhookToken == "" {
		// Closed by default: nobody knows this token, not even Alertmanager.
		b := make([]byte, 32)
		if _, err = rand.Read(b); err != nil {
			return c, fmt.Errorf("generating a webhook token: %w", err)
		}
		c.WebhookToken, c.WebhookTokenGenerated = hex.EncodeToString(b), true
	}
	if c.PingOnCritical, err = strconv.ParseBool(env("PLUMB_PING_ON_CRITICAL", "true")); err != nil {
		return c, fmt.Errorf("PLUMB_PING_ON_CRITICAL: %w", err)
	}
	if c.StatusInterval, err = time.ParseDuration(env("PLUMB_STATUS_INTERVAL", "60s")); err != nil {
		return c, fmt.Errorf("PLUMB_STATUS_INTERVAL: %w", err)
	}
	if c.StatusSlow, err = time.ParseDuration(env("PLUMB_STATUS_SLOW", "2s")); err != nil {
		return c, fmt.Errorf("PLUMB_STATUS_SLOW: %w", err)
	}
	if c.StatusClusterStats, err = strconv.ParseBool(env("PLUMB_STATUS_CLUSTER_STATS", "true")); err != nil {
		return c, fmt.Errorf("PLUMB_STATUS_CLUSTER_STATS: %w", err)
	}
	if c.Discovery, err = strconv.ParseBool(env("PLUMB_STATUS_DISCOVERY", "false")); err != nil {
		return c, fmt.Errorf("PLUMB_STATUS_DISCOVERY: %w", err)
	}
	if _, err = time.LoadLocation(c.TimeZone); err != nil {
		return c, fmt.Errorf("PLUMB_TIMEZONE: %w", err)
	}
	if u := c.StatusHomeURL; u != "" && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return c, fmt.Errorf("PLUMB_STATUS_HOME_URL: want an http(s) URL, got %q", u)
	}
	if u := c.StatusDiscordURL; u != "" && !strings.HasPrefix(u, "https://") {
		return c, fmt.Errorf("PLUMB_STATUS_DISCORD_URL: want an https URL, got %q", u)
	}
	if u := c.AlertsURL; u != "" && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return c, fmt.Errorf("PLUMB_ALERTS_URL: want an http(s) URL, got %q", u)
	}
	if c.StatusServices, err = ParseServices(os.Getenv("PLUMB_STATUS_SERVICES")); err != nil {
		return c, err
	}
	if c.Admin, err = adminFromEnv(); err != nil {
		return c, err
	}
	if c.StatusPlatform, err = ParsePlatform(os.Getenv("PLUMB_STATUS_PLATFORM")); err != nil {
		return c, err
	}

	var missing []string
	for k, v := range map[string]string{
		"PLUMB_DISCORD_TOKEN":    c.DiscordToken,
		"PLUMB_GUILD_ID":         c.GuildID,
		"PLUMB_ALERT_CHANNEL_ID": c.AlertChannelID,
		"PLUMB_PLATFORM_ROLE_ID": c.PlatformRoleID,
	} {
		if v == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return c, fmt.Errorf("missing required settings: %s", strings.Join(missing, ", "))
	}
	return c, nil
}

// ParseServices parses "Name=https://url,Other=https://url2".
func ParseServices(s string) ([]Service, error) {
	var out []Service
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, url, ok := strings.Cut(part, "=")
		name, url = strings.TrimSpace(name), strings.TrimSpace(url)
		if !ok || name == "" || !(strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://")) {
			return nil, fmt.Errorf("PLUMB_STATUS_SERVICES: bad entry %q, want Name=https://url", part)
		}
		out = append(out, Service{Name: name, URL: url})
	}
	return out, nil
}

// adminFromEnv reads the admin panel settings. Partial settings are an
// error, so a typo never leaves the panel half-configured.
func adminFromEnv() (Admin, error) {
	a := Admin{
		Addr:           env("PLUMB_ADMIN_ADDR", ":8082"),
		URL:            strings.TrimRight(os.Getenv("PLUMB_ADMIN_URL"), "/"),
		Issuer:         os.Getenv("PLUMB_OIDC_ISSUER"),
		ClientID:       os.Getenv("PLUMB_OIDC_CLIENT_ID"),
		ViewerGroups:   splitList(os.Getenv("PLUMB_ADMIN_VIEWER_GROUP")),
		OperatorGroups: splitList(os.Getenv("PLUMB_ADMIN_OPERATOR_GROUP")),
	}
	var err error
	if a.ClientSecret, err = secret("PLUMB_OIDC_CLIENT_SECRET"); err != nil {
		return a, err
	}
	if a.Ack, err = strconv.ParseBool(env("PLUMB_ADMIN_ACK", "false")); err != nil {
		return a, fmt.Errorf("PLUMB_ADMIN_ACK: %w", err)
	}
	if a.Notices, err = strconv.ParseBool(env("PLUMB_ADMIN_NOTICES", "false")); err != nil {
		return a, fmt.Errorf("PLUMB_ADMIN_NOTICES: %w", err)
	}
	if a.Issuer == "" && a.ClientID == "" && a.ClientSecret == "" && a.URL == "" {
		if a.Ack || a.Notices {
			return a, fmt.Errorf("PLUMB_ADMIN_ACK or PLUMB_ADMIN_NOTICES is on but the admin panel is off (no PLUMB_OIDC_ISSUER)")
		}
		return a, nil
	}
	var missing []string
	for _, kv := range [][2]string{
		{"PLUMB_OIDC_ISSUER", a.Issuer},
		{"PLUMB_OIDC_CLIENT_ID", a.ClientID},
		{"PLUMB_OIDC_CLIENT_SECRET", a.ClientSecret},
		{"PLUMB_ADMIN_URL", a.URL},
		{"PLUMB_ADMIN_VIEWER_GROUP", strings.Join(a.ViewerGroups, ",")},
	} {
		if kv[1] == "" {
			missing = append(missing, kv[0])
		}
	}
	if len(missing) > 0 {
		return a, fmt.Errorf("admin panel: missing settings: %s", strings.Join(missing, ", "))
	}
	// The session cookie is Secure, so the panel only works over https.
	if !strings.HasPrefix(a.URL, "https://") {
		return a, fmt.Errorf("PLUMB_ADMIN_URL: want an https URL, got %q", a.URL)
	}
	if !strings.HasPrefix(a.Issuer, "https://") {
		return a, fmt.Errorf("PLUMB_OIDC_ISSUER: want an https URL, got %q", a.Issuer)
	}
	if (a.Ack || a.Notices) && len(a.OperatorGroups) == 0 {
		return a, fmt.Errorf("PLUMB_ADMIN_ACK and PLUMB_ADMIN_NOTICES need PLUMB_ADMIN_OPERATOR_GROUP: only operators may use them")
	}
	for _, g := range a.OperatorGroups {
		if slices.Contains(a.ViewerGroups, g) {
			return a, fmt.Errorf("group %q is in both PLUMB_ADMIN_VIEWER_GROUP and PLUMB_ADMIN_OPERATOR_GROUP", g)
		}
	}
	return a, nil
}

// splitList splits "a, b,c" into its non-empty parts.
func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// Workload is one "Platform" row: the pods of the deployments, statefulsets
// and daemonsets in Namespace whose name fully matches Pattern.
type Workload struct {
	Name      string
	Namespace string
	Pattern   string
}

var (
	nsName      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	workloadPat = regexp.MustCompile(`^[a-zA-Z0-9._*+?|()\[\]-]+$`)
)

// ParsePlatform parses "Grafana=operations/grafana.*,Flux=flux-system/.*".
// Pattern is a regular expression on the workload name; only plain name
// characters and regex operators are allowed, so it can't break out of the
// PromQL string it goes into.
func ParsePlatform(s string) ([]Workload, error) {
	var out []Workload
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, sel, ok := strings.Cut(part, "=")
		ns, pat, ok2 := strings.Cut(strings.TrimSpace(sel), "/")
		name = strings.TrimSpace(name)
		if !ok || !ok2 || name == "" || !nsName.MatchString(ns) || !workloadPat.MatchString(pat) {
			return nil, fmt.Errorf("PLUMB_STATUS_PLATFORM: bad entry %q, want Name=namespace/name-regex", part)
		}
		if _, err := regexp.Compile(pat); err != nil {
			return nil, fmt.Errorf("PLUMB_STATUS_PLATFORM: %q: %w", part, err)
		}
		out = append(out, Workload{Name: name, Namespace: ns, Pattern: pat})
	}
	return out, nil
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func secret(k string) (string, error) {
	if v := os.Getenv(k); v != "" {
		return v, nil
	}
	if p := os.Getenv(k + "_FILE"); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return "", fmt.Errorf("%s_FILE: %w", k, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return "", nil
}

// StatusURL is the public status page, linked from alert messages. Empty
// when no PLUMB_STATUS_HOST is set.
func (c Config) StatusURL() string {
	if c.StatusHost == "" {
		return ""
	}
	return "https://" + c.StatusHost + "/"
}
