package admin

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

var sameOrigin = map[string]string{"Origin": "https://plumb.example.com"}

func TestAckOffByDefault(t *testing.T) {
	f := newFixture(t)
	f.issuer.groups = []string{"platform-operators"}
	sess, _ := f.signIn()
	page := f.do("GET", "/alerts", []*http.Cookie{sess}, nil, nil).Body.String()
	if strings.Contains(page, "/alerts/ack") {
		t.Error("no Ack buttons unless PLUMB_ADMIN_ACK is on")
	}
	w := f.do("POST", "/alerts/ack", []*http.Cookie{sess}, url.Values{"csrf": {csrfFrom(page)}, "alert": {"fp-slow"}, "duration": {"1h"}}, sameOrigin)
	if w.Code != http.StatusMethodNotAllowed && w.Code != http.StatusNotFound {
		t.Fatalf("the route must not exist, got %d", w.Code)
	}
	if len(f.created) != 0 {
		t.Fatal("a silence was created with Ack off")
	}
}

func TestAckByOperator(t *testing.T) {
	f := newFixtureWith(t, true)
	f.issuer.groups = []string{"platform-operators"}
	sess, _ := f.signIn()
	page := f.do("GET", "/alerts", []*http.Cookie{sess}, nil, nil).Body.String()
	if strings.Count(page, `action="/alerts/ack"`) != 1 {
		t.Fatal("exactly the one firing alert gets Ack buttons, the acked one none")
	}
	w := f.do("POST", "/alerts/ack", []*http.Cookie{sess}, url.Values{"csrf": {csrfFrom(page)}, "alert": {"fp-slow"}, "duration": {"4h"}}, sameOrigin)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/alerts" {
		t.Fatalf("ack: %d %s", w.Code, w.Body)
	}
	if len(f.created) != 1 {
		t.Fatalf("want one silence, got %d", len(f.created))
	}
	sil := f.created[0]
	if got := sil.EndsAt.Sub(sil.StartsAt); got.Hours() != 4 {
		t.Errorf("duration %v", got)
	}
	if sil.CreatedBy != "mike (admin via Plumb)" {
		t.Errorf("createdBy %q", sil.CreatedBy)
	}
	// The labels come from Alertmanager: all of them, all equality matchers.
	if len(sil.Matchers) != 3 {
		t.Errorf("matchers %+v", sil.Matchers)
	}
	for _, m := range sil.Matchers {
		if !m.IsEqual || m.IsRegex {
			t.Errorf("matcher %+v must be an exact match", m)
		}
	}
	e := f.ring.Entries()[0]
	if e.Message != "ack" || e.Attrs["via"] != "admin" || e.Attrs["user_id"] != "user-1" || e.Attrs["silence"] != "new-silence" {
		t.Errorf("audit line %+v", e)
	}
}

func TestAckRefusals(t *testing.T) {
	f := newFixtureWith(t, true)
	viewer, _ := f.signIn()
	vPage := f.do("GET", "/alerts", []*http.Cookie{viewer}, nil, nil).Body.String()
	if strings.Contains(vPage, "/alerts/ack") {
		t.Error("viewers see no Ack buttons")
	}
	if w := f.do("POST", "/alerts/ack", []*http.Cookie{viewer}, url.Values{"csrf": {csrfFrom(vPage)}, "alert": {"fp-slow"}, "duration": {"1h"}}, sameOrigin); w.Code != http.StatusForbidden {
		t.Errorf("viewer ack: %d", w.Code)
	}

	f.issuer.groups = []string{"platform-operators"}
	op, _ := f.signIn()
	csrf := csrfFrom(f.do("GET", "/alerts", []*http.Cookie{op}, nil, nil).Body.String())
	cases := []struct {
		name string
		form url.Values
		hdr  map[string]string
		want int
	}{
		{"no CSRF token", url.Values{"alert": {"fp-slow"}, "duration": {"1h"}}, sameOrigin, http.StatusForbidden},
		{"other site", url.Values{"csrf": {csrf}, "alert": {"fp-slow"}, "duration": {"1h"}}, map[string]string{"Origin": "https://evil.example.com"}, http.StatusForbidden},
		{"odd duration", url.Values{"csrf": {csrf}, "alert": {"fp-slow"}, "duration": {"720h"}}, sameOrigin, http.StatusBadRequest},
		{"unknown alert", url.Values{"csrf": {csrf}, "alert": {"nope"}, "duration": {"1h"}}, sameOrigin, http.StatusConflict},
		{"already acked", url.Values{"csrf": {csrf}, "alert": {"fp-cert"}, "duration": {"1h"}}, sameOrigin, http.StatusConflict},
		{"no session", nil, sameOrigin, http.StatusFound},
	}
	for _, c := range cases {
		cookies := []*http.Cookie{op}
		if c.form == nil {
			cookies, c.form = nil, url.Values{"csrf": {csrf}, "alert": {"fp-slow"}, "duration": {"1h"}}
		}
		if w := f.do("POST", "/alerts/ack", cookies, c.form, c.hdr); w.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, w.Code, c.want)
		}
	}
	if len(f.created) != 0 {
		t.Fatalf("no refusal may create a silence, got %+v", f.created)
	}
	if e := f.ring.Entries(); e[len(e)-1].Message == "" {
		t.Error("audit ring empty")
	}
}
