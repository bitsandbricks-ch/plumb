package admin

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bitsandbricks-ch/plumb/internal/alertmanager"
	"github.com/bitsandbricks-ch/plumb/internal/audit"
	"github.com/bitsandbricks-ch/plumb/internal/statuspage"
)

// fakeIssuer is a minimal OIDC provider: discovery, keys and a token
// endpoint that checks PKCE and the client secret.
type fakeIssuer struct {
	t         *testing.T
	srv       *httptest.Server
	key       *rsa.PrivateKey
	challenge string // S256 code challenge from the last authorize URL
	nonce     string
	groups    []string
	sub       string
}

func newFakeIssuer(t *testing.T) *fakeIssuer {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIssuer{t: t, key: key, sub: "user-1", groups: []string{"platform-viewers"}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/authorize",
			"token_endpoint": f.srv.URL + "/token", "jwks_uri": f.srv.URL + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k1",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		id, secret, ok := r.BasicAuth()
		if !ok {
			id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
		}
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if id != "plumb" || secret != "s3cret" || b64(sum[:]) != f.challenge || r.PostForm.Get("code") != "good-code" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at", "token_type": "Bearer", "expires_in": 300,
			"id_token": f.idToken(map[string]any{
				"iss": f.srv.URL, "aud": "plumb", "sub": f.sub, "nonce": f.nonce,
				"exp": time.Now().Add(5 * time.Minute).Unix(), "iat": time.Now().Unix(),
				"preferred_username": "mike", "groups": f.groups,
			}),
		})
	})
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (f *fakeIssuer) idToken(claims map[string]any) string {
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	c, _ := json.Marshal(claims)
	signing := b64(h) + "." + b64(c)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if err != nil {
		f.t.Fatal(err)
	}
	return signing + "." + b64(sig)
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type fixture struct {
	t      *testing.T
	issuer *fakeIssuer
	h      http.Handler
	ring   *audit.Ring
	auth   *Auth
	// what the panel wrote
	created  []alertmanager.Silence
	posted   []NoticeForm
	resolved []string
	postBy   string
}

func newFixture(t *testing.T) *fixture { return newFixtureWith(t, false) }

func newFixtureWith(t *testing.T, ack bool) *fixture { return newFixtureOpts(t, Options{Ack: ack}) }

func newFixtureOpts(t *testing.T, opt Options) *fixture {
	f := &fixture{t: t}
	iss := newFakeIssuer(t)
	ring := audit.NewRing(50)
	log := slog.New(audit.NewHandler(slog.NewJSONHandler(io.Discard, nil), ring))
	auth := NewAuth(AuthConfig{
		Issuer: iss.srv.URL, ClientID: "plumb", ClientSecret: "s3cret",
		RedirectURL:  "https://plumb.example.com/auth/callback",
		ViewerGroups: []string{"platform-viewers"}, OperatorGroups: []string{"platform-operators", "platform-admins"},
	}, iss.srv.Client(), log)
	now := time.Now()
	src := Sources{
		Alerts: func(context.Context) ([]alertmanager.ActiveAlert, error) {
			a := alertmanager.ActiveAlert{Fingerprint: "fp-slow", Labels: map[string]string{"alertname": "AppSlowResponses", "severity": "warning", "namespace": "app-demo"}, StartsAt: now.Add(-19 * time.Minute)}
			b := alertmanager.ActiveAlert{Fingerprint: "fp-cert", Labels: map[string]string{"alertname": "CertificateExpiresSoon", "severity": "info"}, StartsAt: now.Add(-48 * time.Hour)}
			b.Status.SilencedBy = []string{"s1"}
			return []alertmanager.ActiveAlert{b, a}, nil
		},
		Silences: func(context.Context) ([]alertmanager.SilenceInfo, error) {
			s := alertmanager.SilenceInfo{ID: "s1", CreatedBy: "mike (Discord via Plumb)", EndsAt: now.Add(time.Hour),
				Matchers: []alertmanager.Matcher{{Name: "alertname", Value: "CertificateExpiresSoon", IsEqual: true}}}
			s.Status.State = "active"
			other := alertmanager.SilenceInfo{ID: "s2", CreatedBy: "someone else", EndsAt: now.Add(time.Hour)}
			return []alertmanager.SilenceInfo{s, other}, nil
		},
		DiscordNotices: func(context.Context) ([]DiscordNotice, error) {
			return []DiscordNotice{{ID: "msg-1", Notice: statuspage.Notice{Title: "Hubra pages load slowly", Kind: "incident", Start: now.Add(-time.Hour)}}}, nil
		},
		FileNotices: func() ([]statuspage.Notice, error) {
			return []statuspage.Notice{{Title: "Postgres minor upgrade", Kind: "maintenance", Start: now.Add(-48 * time.Hour), End: now.Add(-47 * time.Hour)}}, nil
		},
		Services: func() []Service {
			return []Service{{Name: "Demo", Group: "Apps", URL: "https://app.example.com/healthz", Source: "setting"}}
		},
		DiscordReady: func() bool { return true },
		LastWebhook:  func() time.Time { return now.Add(-4 * time.Minute) },
		MetricsPing:  func(context.Context) error { return errors.New("connection refused") },
		Audit:        ring.Entries,
		CreateSilence: func(_ context.Context, sil alertmanager.Silence) (string, error) {
			f.created = append(f.created, sil)
			return "new-silence", nil
		},
		PostNotice: func(_ context.Context, form NoticeForm, by string) (statuspage.Notice, error) {
			if form.Title == "" {
				return statuspage.Notice{}, errors.New("the notice needs a title")
			}
			f.posted, f.postBy = append(f.posted, form), by
			return statuspage.Notice{Title: form.Title, Kind: form.Kind}, nil
		},
		ResolveNotice: func(_ context.Context, id, by string) (statuspage.Notice, error) {
			if id != "msg-1" {
				return statuspage.Notice{}, errors.New("no such notice among Plumb's recent messages")
			}
			f.resolved = append(f.resolved, id)
			return statuspage.Notice{Title: "Hubra pages load slowly"}, nil
		},
	}
	opt.URL, opt.StatusURL, opt.Log = "https://plumb.example.com", "https://status.example.com/", log
	s := New(auth, src, opt)
	f.issuer, f.h, f.ring, f.auth = iss, s.Handler(), ring, auth
	return f
}

func (f *fixture) do(method, target string, cookies []*http.Cookie, body url.Values, hdr map[string]string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(body.Encode())
	}
	r := httptest.NewRequest(method, "https://plumb.example.com"+target, rd)
	if body != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func cookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name && c.MaxAge >= 0 {
			return c
		}
	}
	return nil
}

// signIn runs the whole flow and returns the session cookie.
func (f *fixture) signIn() (*http.Cookie, *httptest.ResponseRecorder) {
	w := f.do("GET", "/login", nil, nil, nil)
	if w.Code != http.StatusFound {
		f.t.Fatalf("/login: %d %s", w.Code, w.Body)
	}
	u, _ := url.Parse(w.Header().Get("Location"))
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" || q.Get("state") == "" {
		f.t.Fatalf("authorize URL lacks PKCE, nonce or state: %s", u)
	}
	f.issuer.challenge, f.issuer.nonce = q.Get("code_challenge"), q.Get("nonce")
	login := cookie(w, loginCookie)
	if login == nil || !login.Secure || !login.HttpOnly || login.SameSite != http.SameSiteLaxMode {
		f.t.Fatalf("login cookie %+v", login)
	}
	cb := f.do("GET", "/auth/callback?code=good-code&state="+url.QueryEscape(q.Get("state")), []*http.Cookie{login}, nil, nil)
	return cookie(cb, sessionCookie), cb
}

func TestSignInAndPages(t *testing.T) {
	f := newFixture(t)

	if w := f.do("GET", "/", nil, nil, nil); w.Code != http.StatusFound || w.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous / should go to sign-in, got %d %s", w.Code, w.Header().Get("Location"))
	}

	sess, cb := f.signIn()
	if cb.Code != http.StatusOK || sess == nil {
		t.Fatalf("callback: %d %s", cb.Code, cb.Body)
	}
	if !sess.Secure || !sess.HttpOnly || sess.SameSite != http.SameSiteStrictMode || !strings.HasPrefix(sess.Name, "__Host-") {
		t.Fatalf("session cookie not locked down: %+v", sess)
	}
	if !strings.Contains(cb.Body.String(), `http-equiv="refresh"`) {
		t.Error("callback should move on with a page, not a redirect (SameSite=Strict)")
	}

	w := f.do("GET", "/", []*http.Cookie{sess}, nil, nil)
	body := w.Body.String()
	for _, want := range []string{"mike · viewer", "AppSlowResponses", "Hubra pages load slowly", "Not reachable", "admin sign-in"} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	if strings.Contains(body, "CertificateExpiresSoon") {
		t.Error("overview lists only firing alerts, not acked ones")
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "unsafe") {
		t.Errorf("CSP %q", csp)
	}

	pages := map[string][]string{
		"/alerts":   {"CertificateExpiresSoon", "acked by mike"},
		"/silences": {"alertname=CertificateExpiresSoon", "s1"},
		"/notices":  {"Postgres minor upgrade", "from git (read-only here)"},
		"/services": {"https://app.example.com/healthz", "setting"},
		"/audit":    {"admin sign-in", "user-1"},
	}
	for path, wants := range pages {
		w := f.do("GET", path, []*http.Cookie{sess}, nil, nil)
		if w.Code != http.StatusOK {
			t.Errorf("%s: %d", path, w.Code)
		}
		for _, want := range wants {
			if !strings.Contains(w.Body.String(), want) {
				t.Errorf("%s lacks %q", path, want)
			}
		}
	}
	if w := f.do("GET", "/silences", []*http.Cookie{sess}, nil, nil); strings.Contains(w.Body.String(), "someone else") {
		t.Error("silences page shows only Plumb's own")
	}
	if w := f.do("POST", "/alerts", []*http.Cookie{sess}, url.Values{}, nil); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("the panel is read-only, POST /alerts gave %d", w.Code)
	}
}

func TestCallbackRefusals(t *testing.T) {
	f := newFixture(t)
	w := f.do("GET", "/login", nil, nil, nil)
	u, _ := url.Parse(w.Header().Get("Location"))
	state := u.Query().Get("state")
	f.issuer.challenge, f.issuer.nonce = u.Query().Get("code_challenge"), u.Query().Get("nonce")
	login := cookie(w, loginCookie)

	// No login cookie: someone else's sign-in link (login CSRF).
	if w := f.do("GET", "/auth/callback?code=good-code&state="+state, nil, nil, nil); w.Code != http.StatusBadRequest || cookie(w, sessionCookie) != nil {
		t.Fatalf("callback without the login cookie: %d", w.Code)
	}
	// Bad code.
	if w := f.do("GET", "/auth/callback?code=bad&state="+state, []*http.Cookie{login}, nil, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad code: %d", w.Code)
	}
	// The state was used up by the failed try: no replay.
	if w := f.do("GET", "/auth/callback?code=good-code&state="+state, []*http.Cookie{login}, nil, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("replayed state: %d", w.Code)
	}

	// Wrong nonce in the ID token.
	w = f.do("GET", "/login", nil, nil, nil)
	u, _ = url.Parse(w.Header().Get("Location"))
	f.issuer.challenge, f.issuer.nonce = u.Query().Get("code_challenge"), "someone-elses"
	if w := f.do("GET", "/auth/callback?code=good-code&state="+u.Query().Get("state"), []*http.Cookie{cookie(w, loginCookie)}, nil, nil); w.Code != http.StatusBadRequest || cookie(w, sessionCookie) != nil {
		t.Fatalf("wrong nonce: %d", w.Code)
	}
}

func TestRoles(t *testing.T) {
	f := newFixture(t)
	f.issuer.groups = []string{"everyone"}
	sess, cb := f.signIn()
	if cb.Code != http.StatusForbidden || sess != nil {
		t.Fatalf("user in no group: %d, cookie %v", cb.Code, sess)
	}
	if e := f.ring.Entries(); len(e) == 0 || e[0].Message != "admin sign-in denied" {
		t.Errorf("a denied sign-in must be audited, got %+v", e)
	}

	f.issuer.groups = []string{"everyone", "platform-admins"}
	sess, _ = f.signIn()
	if w := f.do("GET", "/", []*http.Cookie{sess}, nil, nil); !strings.Contains(w.Body.String(), "mike · operator") {
		t.Error("operator group should give the operator role, which includes viewing")
	}
}

func TestLogout(t *testing.T) {
	f := newFixture(t)
	sess, _ := f.signIn()
	page := f.do("GET", "/", []*http.Cookie{sess}, nil, nil).Body.String()
	token := csrfFrom(page)
	if token == "" {
		t.Fatal("no CSRF token on the page")
	}

	origin := map[string]string{"Origin": "https://plumb.example.com"}
	if w := f.do("POST", "/logout", []*http.Cookie{sess}, url.Values{"csrf": {"wrong"}}, origin); w.Code != http.StatusForbidden {
		t.Fatalf("wrong CSRF token: %d", w.Code)
	}
	if w := f.do("POST", "/logout", []*http.Cookie{sess}, url.Values{"csrf": {token}}, map[string]string{"Origin": "https://evil.example.com"}); w.Code != http.StatusForbidden {
		t.Fatalf("foreign origin: %d", w.Code)
	}
	if w := f.do("POST", "/logout", []*http.Cookie{sess}, url.Values{"csrf": {token}}, origin); w.Code != http.StatusOK {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := f.do("GET", "/", []*http.Cookie{sess}, nil, nil); w.Code != http.StatusFound {
		t.Fatalf("the old session must be gone, got %d", w.Code)
	}
}

func TestSessionExpires(t *testing.T) {
	f := newFixture(t)
	sess, _ := f.signIn()
	// Move the clock past the session lifetime.
	f.auth.now = func() time.Time { return time.Now().Add(sessionTTL + time.Minute) }
	if w := f.do("GET", "/", []*http.Cookie{sess}, nil, nil); w.Code != http.StatusFound {
		t.Fatalf("expired session still works: %d", w.Code)
	}
}

func TestSignInRateLimit(t *testing.T) {
	f := newFixture(t)
	var last int
	for range signInsPerMinute + 1 {
		last = f.do("GET", "/login", nil, nil, nil).Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("got %d after %d sign-in starts", last, signInsPerMinute+1)
	}
}

func TestIssuerDownAtStart(t *testing.T) {
	auth := NewAuth(AuthConfig{Issuer: "https://127.0.0.1:1", ClientID: "plumb", ClientSecret: "x", ViewerGroups: []string{"v"}}, nil, quiet())
	h := New(auth, Sources{}, Options{URL: "https://plumb.example.com", Log: quiet()}).Handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "https://plumb.example.com/login", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d", w.Code)
	}
}

func csrfFrom(page string) string {
	i := strings.Index(page, `name="csrf" value="`)
	if i < 0 {
		return ""
	}
	token := page[i+len(`name="csrf" value="`):]
	return token[:strings.Index(token, `"`)]
}
