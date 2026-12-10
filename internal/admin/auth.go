package admin

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Role is what a signed-in user may do. The handbook names: a viewer reads,
// an operator may also use the panel's buttons.
type Role int

const (
	RoleNone Role = iota
	RoleViewer
	RoleOperator
)

func (r Role) String() string {
	switch r {
	case RoleViewer:
		return "viewer"
	case RoleOperator:
		return "operator"
	}
	return "none"
}

// User is a signed-in person, as the identity provider named them.
type User struct {
	ID   string // the OIDC subject
	Name string
	Role Role
}

const (
	sessionCookie = "__Host-plumb_session"
	loginCookie   = "__Host-plumb_login"
	sessionTTL    = 8 * time.Hour
	loginTTL      = 10 * time.Minute
	// Caps on the in-memory maps, so a flood of sign-in starts can't eat
	// the pod's memory.
	maxPending  = 500
	maxSessions = 500
	// Sign-in starts and callbacks allowed per minute, for everyone
	// together (behind the ingress every request has the same address).
	signInsPerMinute = 30
)

// AuthConfig is what the OIDC client needs.
type AuthConfig struct {
	Issuer         string
	ClientID       string
	ClientSecret   string
	RedirectURL    string // <admin URL>/auth/callback
	ViewerGroups   []string
	OperatorGroups []string // empty: nobody is an operator
}

type session struct {
	user    User
	csrf    string
	expires time.Time
}

type pendingLogin struct {
	verifier string
	nonce    string
	expires  time.Time
}

// Auth signs people in with OpenID Connect (authorization code flow with
// PKCE and a nonce) and keeps their sessions in memory. A restart signs
// everyone out, which is fine for one replica and keeps Plumb stateless.
type Auth struct {
	cfg  AuthConfig
	http *http.Client
	log  *slog.Logger
	now  func() time.Time

	mu       sync.Mutex
	provider *oidc.Provider
	verifier *oidc.IDTokenVerifier
	oauth    *oauth2.Config
	pending  map[string]pendingLogin
	sessions map[string]session
	window   time.Time
	attempts int
}

// NewAuth builds the sign-in side. It contacts the issuer only on the first
// sign-in, so Plumb still starts (and posts alerts) when the issuer is down.
func NewAuth(cfg AuthConfig, client *http.Client, log *slog.Logger) *Auth {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &Auth{
		cfg: cfg, http: client, log: log, now: time.Now,
		pending: map[string]pendingLogin{}, sessions: map[string]session{},
	}
}

// ctx carries our HTTP client to go-oidc and x/oauth2.
func (a *Auth) ctx(parent context.Context) context.Context {
	return oidc.ClientContext(parent, a.http)
}

// setup discovers the issuer once, and again after a failure.
func (a *Auth) setup() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.provider != nil {
		return nil
	}
	// go-oidc keeps this context for fetching signing keys later, so it
	// must not be a request's context.
	p, err := oidc.NewProvider(a.ctx(context.Background()), a.cfg.Issuer)
	if err != nil {
		return err
	}
	a.provider = p
	a.verifier = p.Verifier(&oidc.Config{ClientID: a.cfg.ClientID})
	a.oauth = &oauth2.Config{
		ClientID: a.cfg.ClientID, ClientSecret: a.cfg.ClientSecret,
		Endpoint: p.Endpoint(), RedirectURL: a.cfg.RedirectURL,
		Scopes: []string{oidc.ScopeOpenID, "profile"},
	}
	return nil
}

// allowAttempt is a fixed-window rate limit on sign-in traffic.
func (a *Auth) allowAttempt() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if now.Sub(a.window) >= time.Minute {
		a.window, a.attempts = now, 0
	}
	a.attempts++
	return a.attempts <= signInsPerMinute
}

func randomString() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// pruneLocked drops expired entries. Callers hold a.mu.
func (a *Auth) pruneLocked(now time.Time) {
	for k, p := range a.pending {
		if now.After(p.expires) {
			delete(a.pending, k)
		}
	}
	for k, s := range a.sessions {
		if now.After(s.expires) {
			delete(a.sessions, k)
		}
	}
}

var errBusy = errors.New("too many sign-ins in progress, try again in a few minutes")

// begin starts a sign-in and returns the issuer URL to send the browser to.
func (a *Auth) begin(w http.ResponseWriter) (string, error) {
	if err := a.setup(); err != nil {
		return "", fmt.Errorf("the sign-in provider is not reachable: %w", err)
	}
	state, nonce, verifier := randomString(), randomString(), oauth2.GenerateVerifier()
	a.mu.Lock()
	now := a.now()
	if len(a.pending) >= maxPending {
		a.pruneLocked(now)
	}
	if len(a.pending) >= maxPending {
		a.mu.Unlock()
		return "", errBusy
	}
	a.pending[state] = pendingLogin{verifier: verifier, nonce: nonce, expires: now.Add(loginTTL)}
	authURL := a.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce))
	a.mu.Unlock()

	// Binds the sign-in to this browser, so nobody can finish it in
	// someone else's (login CSRF). Lax: it must come back on the
	// cross-site redirect from the issuer.
	http.SetCookie(w, &http.Cookie{
		Name: loginCookie, Value: state, Path: "/", MaxAge: int(loginTTL.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	return authURL, nil
}

// errDenied means the sign-in worked but the user is in neither group.
type errDenied struct{ user User }

func (e errDenied) Error() string { return "not in the viewer or operator group" }

// finish completes a sign-in from the callback request and returns the new
// session ID.
func (a *Auth) finish(w http.ResponseWriter, r *http.Request) (string, User, error) {
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		return "", User{}, fmt.Errorf("the sign-in provider refused: %s", truncate(e, 100))
	}
	state := q.Get("state")
	c, err := r.Cookie(loginCookie)
	// The cookie is single use either way.
	http.SetCookie(w, &http.Cookie{Name: loginCookie, Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	if err != nil || state == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(state)) != 1 {
		return "", User{}, errors.New("this sign-in was not started in this browser")
	}
	a.mu.Lock()
	p, ok := a.pending[state]
	delete(a.pending, state)
	oauth, verifier := a.oauth, a.verifier
	now := a.now()
	a.mu.Unlock()
	if !ok || now.After(p.expires) || oauth == nil {
		return "", User{}, errors.New("this sign-in expired, please start again")
	}

	ctx, cancel := context.WithTimeout(a.ctx(r.Context()), 15*time.Second)
	defer cancel()
	tok, err := oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(p.verifier))
	if err != nil {
		return "", User{}, fmt.Errorf("exchanging the sign-in code failed: %w", err)
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok {
		return "", User{}, errors.New("the sign-in provider sent no ID token")
	}
	idt, err := verifier.Verify(ctx, raw)
	if err != nil {
		return "", User{}, fmt.Errorf("the ID token is not valid: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(p.nonce)) != 1 {
		return "", User{}, errors.New("the ID token does not belong to this sign-in")
	}
	var claims struct {
		PreferredUsername string   `json:"preferred_username"`
		Name              string   `json:"name"`
		Groups            []string `json:"groups"`
	}
	if err := idt.Claims(&claims); err != nil {
		return "", User{}, fmt.Errorf("reading the ID token: %w", err)
	}
	u := User{ID: idt.Subject, Name: firstNonEmpty(claims.PreferredUsername, claims.Name, idt.Subject)}
	u.Role = a.roleFor(claims.Groups)
	if u.Role == RoleNone {
		return "", u, errDenied{u}
	}

	sid := randomString()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.sessions) >= maxSessions {
		a.pruneLocked(now)
	}
	if len(a.sessions) >= maxSessions {
		return "", u, errBusy
	}
	a.sessions[sid] = session{user: u, csrf: randomString(), expires: now.Add(sessionTTL)}
	// Strict: the browser never sends it on a request another site starts.
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: sid, Path: "/", MaxAge: int(sessionTTL.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	return sid, u, nil
}

// roleFor maps the ID token's groups to a role. Operator includes viewer.
func (a *Auth) roleFor(groups []string) Role {
	in := func(want []string) bool {
		return slices.ContainsFunc(groups, func(g string) bool { return slices.Contains(want, g) })
	}
	switch {
	case in(a.cfg.OperatorGroups):
		return RoleOperator
	case in(a.cfg.ViewerGroups):
		return RoleViewer
	}
	return RoleNone
}

// current returns the request's session, if it has a live one.
func (a *Auth) current(r *http.Request) (session, string, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return session{}, "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[c.Value]
	if !ok {
		return session{}, "", false
	}
	if a.now().After(s.expires) {
		delete(a.sessions, c.Value)
		return session{}, "", false
	}
	return s, c.Value, true
}

// end signs the session out.
func (a *Auth) end(w http.ResponseWriter, sid string) {
	a.mu.Lock()
	delete(a.sessions, sid)
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// truncate cuts s to n runes.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
