// Package admin is Plumb's admin panel: a mesh-only web page behind OIDC
// sign-in that shows what Plumb sees (bot health, alerts, silences, notices,
// status page services, the audit log).
//
// It is read-only. It never changes Alertmanager, Discord or the cluster.
// It serves its own listener, never the public status page's.
package admin

import (
	"cmp"
	"context"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/bitsandbricks-ch/plumb/internal/alertmanager"
	"github.com/bitsandbricks-ch/plumb/internal/audit"
	"github.com/bitsandbricks-ch/plumb/internal/statuspage"
)

//go:embed templates/*.html assets/*
var files embed.FS

// Service is one entry on the public status page, and where it came from.
type Service struct {
	Name   string
	Group  string
	URL    string
	Source string // "setting" or "IngressRoute label"
}

// Sources is everything the panel reads. A nil func hides its part.
type Sources struct {
	Alerts         func(ctx context.Context) ([]alertmanager.ActiveAlert, error)
	Silences       func(ctx context.Context) ([]alertmanager.SilenceInfo, error)
	DiscordNotices func(ctx context.Context) ([]DiscordNotice, error)
	FileNotices    func() ([]statuspage.Notice, error)
	Services       func() []Service
	DiscordReady   func() bool
	LastWebhook    func() time.Time
	MetricsPing    func(ctx context.Context) error
	Audit          func() []audit.Entry
	// CreateSilence is the Ack write. Used only when Options.Ack is on.
	CreateSilence func(ctx context.Context, sil alertmanager.Silence) (string, error)
	// PostNotice and ResolveNotice are the notice writes, used only when
	// Options.Notices is on. by names the person, as shown in Discord.
	PostNotice    func(ctx context.Context, form NoticeForm, by string) (statuspage.Notice, error)
	ResolveNotice func(ctx context.Context, id, by string) (statuspage.Notice, error)
}

// DiscordNotice is a notice posted as Plumb's message in Discord.
type DiscordNotice struct {
	ID     string // the Discord message ID
	Notice statuspage.Notice
}

// Options configure the panel.
type Options struct {
	URL       string // the panel's own https URL, no trailing slash
	StatusURL string // the public status page, linked from the header; optional
	Location  *time.Location
	Log       *slog.Logger
	// Ack turns on the Ack buttons for operators (PLUMB_ADMIN_ACK).
	Ack bool
	// Notices lets operators post and resolve notices (PLUMB_ADMIN_NOTICES).
	Notices bool
}

// Server is the admin panel.
type Server struct {
	auth *Auth
	src  Sources
	opt  Options
	now  func() time.Time
	tmpl map[string]*template.Template
}

// New builds the panel.
func New(auth *Auth, src Sources, opt Options) *Server {
	if opt.Location == nil {
		opt.Location = time.Local
	}
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	s := &Server{auth: auth, src: src, opt: opt, now: time.Now, tmpl: map[string]*template.Template{}}
	funcs := template.FuncMap{"when": s.when, "ago": s.ago, "table": func(rows []alertRow, p page) alertTable {
		return alertTable{Rows: rows, CanAck: p.CanAck, CSRF: p.CSRF, Durations: ackChoices}
	}, "notice": func(row noticeRow, p page) noticeView {
		return noticeView{noticeRow: row, CanResolve: p.CanNotice && row.ID != "" && !row.Past, CSRF: p.CSRF}
	}}
	for _, page := range []string{"message", "overview", "alerts", "silences", "notices", "services", "audit"} {
		s.tmpl[page] = template.Must(template.New("layout.html").Funcs(funcs).ParseFS(files, "templates/layout.html", "templates/partials.html", "templates/"+page+".html"))
	}
	return s
}

// Handler serves the panel. Every page but sign-in needs a session with at
// least the viewer role, checked on each request.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	assets, _ := fs.Sub(files, "assets")
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServerFS(assets)))
	mux.HandleFunc("GET /login", s.login)
	mux.HandleFunc("GET /auth/callback", s.callback)
	mux.HandleFunc("POST /logout", s.logout)
	if s.opt.Ack && s.src.CreateSilence != nil {
		mux.HandleFunc("POST /alerts/ack", s.operator(s.ack))
	}
	if s.noticesOn() {
		mux.HandleFunc("POST /notices", s.operator(s.postNotice))
		mux.HandleFunc("POST /notices/resolve", s.operator(s.resolveNotice))
	}

	pages := map[string]func(ctx context.Context) (any, error){
		"/{$}":      s.overview,
		"/alerts":   s.alertsPage,
		"/silences": s.silencesPage,
		"/notices":  s.noticesPage,
		"/services": s.servicesPage,
		"/audit":    s.auditPage,
	}
	for path, build := range pages {
		name := strings.Trim(strings.TrimSuffix(path, "{$}"), "/")
		if name == "" {
			name = "overview"
		}
		mux.HandleFunc("GET "+path, s.viewer(func(w http.ResponseWriter, r *http.Request, sess session) {
			ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
			defer cancel()
			data, err := build(ctx)
			if err != nil {
				s.render(w, http.StatusBadGateway, "message", page{User: &sess.user, CSRF: sess.csrf, Title: "Could not load this page", Text: err.Error()})
				return
			}
			s.render(w, http.StatusOK, name, page{User: &sess.user, CSRF: sess.csrf, Nav: name, Data: data, CanAck: s.canAck(sess), CanNotice: s.canNotice(sess)})
		}))
	}
	return headers(mux)
}

// page is what every template gets.
type page struct {
	User      *User
	CSRF      string
	Nav       string
	Title     string
	Text      string
	Link      string
	LinkText  string
	Refresh   string
	StatusURL string
	CanAck    bool
	CanNotice bool
	Data      any
}

func (s *Server) render(w http.ResponseWriter, code int, name string, p page) {
	p.StatusURL = s.opt.StatusURL
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	if err := s.tmpl[name].Execute(w, p); err != nil {
		s.opt.Log.Error("rendering admin page", "page", name, "err", err)
	}
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// viewer wraps a page that needs a signed-in viewer or operator.
func (s *Server) viewer(next func(http.ResponseWriter, *http.Request, session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, _, ok := s.auth.current(r)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		if sess.user.Role < RoleViewer {
			s.render(w, http.StatusForbidden, "message", page{Title: "No access", Text: "Your account may not see the Plumb admin panel."})
			return
		}
		next(w, r, sess)
	}
}

// operator wraps a write: a signed-in operator, a same-origin form post and
// the session's CSRF token, all checked here on the server.
func (s *Server) operator(next func(http.ResponseWriter, *http.Request, session)) http.HandlerFunc {
	return s.viewer(func(w http.ResponseWriter, r *http.Request, sess session) {
		if !s.validPost(r, sess) {
			http.Error(w, "bad request", http.StatusForbidden)
			return
		}
		if sess.user.Role < RoleOperator {
			s.opt.Log.Warn("admin write denied", "audit", true, "via", "admin", "user", sess.user.Name, "user_id", sess.user.ID, "path", r.URL.Path)
			s.render(w, http.StatusForbidden, "message", page{User: &sess.user, CSRF: sess.csrf, Title: "Operators only", Text: "Your account may look but not change anything.", Link: "/", LinkText: "Back"})
			return
		}
		next(w, r, sess)
	})
}

// validPost checks the CSRF token and the request's origin.
func (s *Server) validPost(r *http.Request, sess session) bool {
	r.Body = http.MaxBytesReader(nil, r.Body, 16<<10)
	return s.sameOrigin(r) && subtle.ConstantTimeCompare([]byte(r.PostFormValue("csrf")), []byte(sess.csrf)) == 1
}

func (s *Server) canAck(sess session) bool {
	return s.opt.Ack && s.src.CreateSilence != nil && sess.user.Role >= RoleOperator
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.auth.allowAttempt() {
		s.render(w, http.StatusTooManyRequests, "message", page{Title: "Too many sign-ins", Text: "Please wait a minute and try again."})
		return
	}
	if _, _, ok := s.auth.current(r); ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	to, err := s.auth.begin(w)
	if err != nil {
		s.opt.Log.Error("admin sign-in could not start", "err", err)
		s.render(w, http.StatusServiceUnavailable, "message", page{Title: "Sign-in is not available", Text: "The sign-in provider can't be reached right now. Try again in a minute.", Link: "/login", LinkText: "Try again"})
		return
	}
	http.Redirect(w, r, to, http.StatusFound)
}

func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	if !s.auth.allowAttempt() {
		s.render(w, http.StatusTooManyRequests, "message", page{Title: "Too many sign-ins", Text: "Please wait a minute and try again."})
		return
	}
	_, u, err := s.auth.finish(w, r)
	var denied errDenied
	switch {
	case errors.As(err, &denied):
		s.opt.Log.Warn("admin sign-in denied", "audit", true, "via", "admin", "user", u.Name, "user_id", u.ID)
		s.render(w, http.StatusForbidden, "message", page{Title: "No access", Text: "You signed in as " + u.Name + ", but that account is not in the group that may see the Plumb admin panel."})
		return
	case err != nil:
		s.opt.Log.Warn("admin sign-in failed", "err", err)
		s.render(w, http.StatusBadRequest, "message", page{Title: "Sign-in failed", Text: err.Error(), Link: "/login", LinkText: "Start again"})
		return
	}
	s.opt.Log.Info("admin sign-in", "audit", true, "via", "admin", "user", u.Name, "user_id", u.ID, "role", u.Role.String())
	// A page that moves on by itself, not a redirect: browsers withhold a
	// SameSite=Strict cookie on a redirect that began on another site.
	s.render(w, http.StatusOK, "message", page{Title: "Signed in", Text: "Opening the admin panel…", Link: "/", LinkText: "Continue", Refresh: "0;url=/"})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	sess, sid, ok := s.auth.current(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if !s.validPost(r, sess) {
		http.Error(w, "bad request", http.StatusForbidden)
		return
	}
	s.auth.end(w, sid)
	s.opt.Log.Info("admin sign-out", "audit", true, "via", "admin", "user", sess.user.Name, "user_id", sess.user.ID)
	s.render(w, http.StatusOK, "message", page{Title: "Signed out", Text: "You are signed out of the Plumb admin panel.", Link: "/login", LinkText: "Sign in again"})
}

// sameOrigin checks Origin (or Referer) on a form post, a second line
// behind the CSRF token.
func (s *Server) sameOrigin(r *http.Request) bool {
	want, err := url.Parse(s.opt.URL)
	if err != nil {
		return false
	}
	from := r.Header.Get("Origin")
	if from == "" {
		from = r.Header.Get("Referer")
	}
	got, err := url.Parse(from)
	return err == nil && got.Scheme == want.Scheme && got.Host == want.Host
}

// ---- views ----

type health struct {
	Name, State, Detail string
	OK                  bool
}

type alertRow struct {
	Fingerprint                    string
	Labels                         map[string]string
	Severity, Name, Summary, Where string
	Since                          time.Time
	State                          string // firing, acked, silenced, inhibited
	Note                           string
}

type noticeRow struct {
	statuspage.Notice
	ID     string // Discord message ID; empty for git notices
	Source string
	Past   bool
}

type overviewData struct {
	Health      []health
	Firing      []alertRow
	AlertsError string
	Notices     []noticeRow
	Audit       []auditRow
}

func (s *Server) overview(ctx context.Context) (any, error) {
	d := overviewData{}
	if s.src.DiscordReady != nil {
		h := health{Name: "Discord", State: "Disconnected"}
		if s.src.DiscordReady() {
			h.State, h.OK = "Connected", true
		}
		d.Health = append(d.Health, h)
	}
	if s.src.LastWebhook != nil {
		h := health{Name: "Alertmanager", State: "Receiving", OK: true}
		if t := s.src.LastWebhook(); t.IsZero() {
			h.State, h.Detail = "Waiting", "no webhook since Plumb started"
		} else {
			h.Detail = "last webhook " + s.ago(t)
		}
		d.Health = append(d.Health, h)
	}
	if s.src.MetricsPing != nil {
		start := s.now()
		h := health{Name: "VictoriaMetrics", State: "Reachable", OK: true}
		if err := s.src.MetricsPing(ctx); err != nil {
			h.State, h.OK, h.Detail = "Not reachable", false, truncate(err.Error(), 120)
		} else {
			h.Detail = fmt.Sprintf("query %d ms", s.now().Sub(start).Milliseconds())
		}
		d.Health = append(d.Health, h)
	}
	if s.src.Services != nil {
		svc := s.src.Services()
		labelled := 0
		for _, x := range svc {
			if x.Source != "setting" {
				labelled++
			}
		}
		d.Health = append(d.Health, health{Name: "Status page", State: plural(len(svc), "service"), OK: true,
			Detail: fmt.Sprintf("%d from labels, %d from settings", labelled, len(svc)-labelled)})
	}
	rows, err := s.alerts(ctx)
	if err != nil {
		d.AlertsError = err.Error()
	}
	for _, a := range rows {
		if a.State == "firing" {
			d.Firing = append(d.Firing, a)
		}
	}
	notices, _ := s.notices(ctx)
	for _, n := range notices {
		if !n.Past {
			d.Notices = append(d.Notices, n)
		}
	}
	d.Audit = s.audit()
	if len(d.Audit) > 8 {
		d.Audit = d.Audit[:8]
	}
	return d, nil
}

var severityRank = map[string]int{"critical": 0, "warning": 1, "info": 2}

func (s *Server) alerts(ctx context.Context) ([]alertRow, error) {
	if s.src.Alerts == nil {
		return nil, nil
	}
	list, err := s.src.Alerts(ctx)
	if err != nil {
		return nil, fmt.Errorf("alertmanager: %s", truncate(err.Error(), 200))
	}
	silences := map[string]alertmanager.SilenceInfo{}
	if s.src.Silences != nil {
		if sl, err := s.src.Silences(ctx); err == nil {
			for _, x := range sl {
				silences[x.ID] = x
			}
		}
	}
	var out []alertRow
	for _, a := range list {
		r := alertRow{
			Fingerprint: a.Fingerprint, Labels: a.Labels,
			Severity: cmp.Or(a.Labels["severity"], "none"), Name: a.Labels["alertname"],
			Summary: cmp.Or(a.Annotations["summary"], a.Annotations["description"]),
			Where:   cmp.Or(a.Labels["namespace"], a.Labels["job"], a.Labels["instance"]),
			Since:   a.StartsAt, State: "firing",
		}
		switch {
		case len(a.Status.SilencedBy) > 0:
			r.State = "silenced"
			for _, id := range a.Status.SilencedBy {
				if x, ok := silences[id]; ok {
					if isPlumbSilence(x) {
						r.State = "acked"
					}
					r.Note = fmt.Sprintf("by %s until %s", ackedBy(x), s.when(x.EndsAt))
					break
				}
			}
		case len(a.Status.InhibitedBy) > 0:
			r.State = "inhibited"
		}
		out = append(out, r)
	}
	slices.SortStableFunc(out, func(a, b alertRow) int {
		return cmp.Or(
			cmp.Compare(stateRank(a.State), stateRank(b.State)),
			cmp.Compare(rankOf(a.Severity), rankOf(b.Severity)),
			a.Since.Compare(b.Since),
		)
	})
	return out, nil
}

func rankOf(sev string) int {
	if r, ok := severityRank[sev]; ok {
		return r
	}
	return 3
}

func stateRank(s string) int {
	return map[string]int{"firing": 0, "acked": 1, "silenced": 2, "inhibited": 3}[s]
}

func isPlumbSilence(x alertmanager.SilenceInfo) bool {
	return strings.HasSuffix(x.CreatedBy, "via Plumb)")
}

// ackedBy is the person in "mike (Discord via Plumb)".
func ackedBy(x alertmanager.SilenceInfo) string {
	name, _, _ := strings.Cut(x.CreatedBy, " (")
	return cmp.Or(name, "unknown")
}

func (s *Server) alertsPage(ctx context.Context) (any, error) {
	return s.alerts(ctx)
}

type silenceRow struct {
	ID, By, State, Comment, Matchers string
	Ends                             time.Time
}

func (s *Server) silencesPage(ctx context.Context) (any, error) {
	if s.src.Silences == nil {
		return []silenceRow(nil), nil
	}
	list, err := s.src.Silences(ctx)
	if err != nil {
		return nil, fmt.Errorf("alertmanager: %s", truncate(err.Error(), 200))
	}
	now := s.now()
	var out []silenceRow
	for _, x := range list {
		// Plumb's own silences only; expired ones for a day.
		if !isPlumbSilence(x) || (x.Status.State == "expired" && now.Sub(x.EndsAt) > 24*time.Hour) {
			continue
		}
		var m []string
		for _, mt := range x.Matchers {
			op := "="
			if mt.IsRegex {
				op = "=~"
			}
			m = append(m, mt.Name+op+mt.Value)
		}
		out = append(out, silenceRow{ID: x.ID, By: ackedBy(x), State: x.Status.State, Comment: x.Comment, Matchers: strings.Join(m, ", "), Ends: x.EndsAt})
	}
	slices.SortFunc(out, func(a, b silenceRow) int { return b.Ends.Compare(a.Ends) })
	return out, nil
}

func (s *Server) notices(ctx context.Context) ([]noticeRow, error) {
	now := s.now()
	var out []noticeRow
	var errs []string
	add := func(n statuspage.Notice, id, source string) {
		out = append(out, noticeRow{Notice: n, ID: id, Source: source, Past: !n.End.IsZero() && !n.End.After(now)})
	}
	if s.src.DiscordNotices != nil {
		ns, err := s.src.DiscordNotices(ctx)
		if err != nil {
			errs = append(errs, "Discord: "+truncate(err.Error(), 200))
		}
		for _, n := range ns {
			add(n.Notice, n.ID, "Discord")
		}
	}
	if s.src.FileNotices != nil {
		ns, err := s.src.FileNotices()
		if err != nil {
			errs = append(errs, "notices file: "+truncate(err.Error(), 200))
		}
		for _, n := range ns {
			add(n, "", "git")
		}
	}
	slices.SortStableFunc(out, func(a, b noticeRow) int { return b.Start.Compare(a.Start) })
	if len(errs) > 0 {
		return out, errors.New(strings.Join(errs, "; "))
	}
	return out, nil
}

type noticesData struct {
	Current, Past []noticeRow
	Error         string
}

func (s *Server) noticesPage(ctx context.Context) (any, error) {
	all, err := s.notices(ctx)
	d := noticesData{}
	if err != nil {
		d.Error = err.Error()
	}
	for _, n := range all {
		if n.Past {
			d.Past = append(d.Past, n)
		} else {
			d.Current = append(d.Current, n)
		}
	}
	return d, nil
}

func (s *Server) servicesPage(context.Context) (any, error) {
	if s.src.Services == nil {
		return []Service(nil), nil
	}
	return s.src.Services(), nil
}

type auditRow struct {
	Time          time.Time
	What, Who, ID string
	Via           string
	Details       string
}

func (s *Server) audit() []auditRow {
	if s.src.Audit == nil {
		return nil
	}
	var out []auditRow
	for _, e := range s.src.Audit() {
		r := auditRow{Time: e.Time, What: e.Message, Who: e.Attrs["user"], ID: e.Attrs["user_id"], Via: cmp.Or(e.Attrs["via"], "Discord")}
		var parts []string
		for _, k := range slices.Sorted(maps.Keys(e.Attrs)) {
			switch k {
			case "user", "user_id", "via":
				continue
			}
			parts = append(parts, k+"="+e.Attrs[k])
		}
		r.Details = strings.Join(parts, " ")
		out = append(out, r)
	}
	return out
}

func (s *Server) auditPage(context.Context) (any, error) { return s.audit(), nil }

// when formats a time in the panel's time zone.
func (s *Server) when(t time.Time) string {
	if t.IsZero() {
		return "–"
	}
	t = t.In(s.opt.Location)
	now := s.now().In(s.opt.Location)
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("Mon 2 Jan 15:04")
}

// ago is a short relative time, like "4 min ago".
func (s *Server) ago(t time.Time) string {
	if t.IsZero() {
		return "–"
	}
	d := s.now().Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d d ago", int(d.Hours()/24))
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
