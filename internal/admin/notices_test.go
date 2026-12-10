package admin

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestNoticesOffByDefault(t *testing.T) {
	f := newFixture(t)
	f.issuer.groups = []string{"platform-operators"}
	sess, _ := f.signIn()
	page := f.do("GET", "/notices", []*http.Cookie{sess}, nil, nil).Body.String()
	if strings.Contains(page, `action="/notices"`) || strings.Contains(page, "/notices/resolve") {
		t.Error("no notice form or Resolve button unless PLUMB_ADMIN_NOTICES is on")
	}
	form := url.Values{"csrf": {csrfFrom(page)}, "kind": {"info"}, "title": {"x"}}
	if w := f.do("POST", "/notices", []*http.Cookie{sess}, form, sameOrigin); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /notices with notices off: %d", w.Code)
	}
	if len(f.posted) != 0 {
		t.Fatal("posted with notices off")
	}
}

func TestNoticesByOperator(t *testing.T) {
	f := newFixtureOpts(t, Options{Notices: true})
	f.issuer.groups = []string{"platform-operators"}
	sess, _ := f.signIn()
	page := f.do("GET", "/notices", []*http.Cookie{sess}, nil, nil).Body.String()
	if !strings.Contains(page, `action="/notices"`) || strings.Count(page, `action="/notices/resolve"`) != 1 {
		t.Fatal("operators get the form and one Resolve button (the Discord notice, not the git one)")
	}
	csrf := csrfFrom(page)
	w := f.do("POST", "/notices", []*http.Cookie{sess}, url.Values{"csrf": {csrf}, "kind": {"maintenance"}, "title": {"Cluster upgrade"}, "duration": {"30m"}}, sameOrigin)
	if w.Code != http.StatusSeeOther || len(f.posted) != 1 || f.postBy != "mike (admin)" || f.posted[0].Duration != "30m" {
		t.Fatalf("post: %d %+v by %q", w.Code, f.posted, f.postBy)
	}
	if e := f.ring.Entries()[0]; e.Message != "notice" || e.Attrs["via"] != "admin" || e.Attrs["title"] != "Cluster upgrade" {
		t.Errorf("audit %+v", e)
	}
	if w := f.do("POST", "/notices", []*http.Cookie{sess}, url.Values{"csrf": {csrf}, "kind": {"info"}}, sameOrigin); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "The notice needs a title.") {
		t.Errorf("invalid notice: %d", w.Code)
	}

	if w := f.do("POST", "/notices/resolve", []*http.Cookie{sess}, url.Values{"csrf": {csrf}, "notice": {"msg-1"}}, sameOrigin); w.Code != http.StatusSeeOther || len(f.resolved) != 1 {
		t.Fatalf("resolve: %d", w.Code)
	}
	if e := f.ring.Entries()[0]; e.Message != "notice resolved" || e.Attrs["user_id"] != "user-1" {
		t.Errorf("audit %+v", e)
	}
	if w := f.do("POST", "/notices/resolve", []*http.Cookie{sess}, url.Values{"csrf": {csrf}, "notice": {"someone-elses"}}, sameOrigin); w.Code != http.StatusConflict {
		t.Errorf("unknown notice: %d", w.Code)
	}
}

func TestNoticesRefusals(t *testing.T) {
	f := newFixtureOpts(t, Options{Notices: true})
	viewer, _ := f.signIn()
	page := f.do("GET", "/notices", []*http.Cookie{viewer}, nil, nil).Body.String()
	if strings.Contains(page, `action="/notices"`) {
		t.Error("viewers get no form")
	}
	csrf := csrfFrom(page)
	if w := f.do("POST", "/notices", []*http.Cookie{viewer}, url.Values{"csrf": {csrf}, "kind": {"info"}, "title": {"x"}}, sameOrigin); w.Code != http.StatusForbidden {
		t.Errorf("viewer post: %d", w.Code)
	}
	if w := f.do("POST", "/notices/resolve", []*http.Cookie{viewer}, url.Values{"csrf": {csrf}, "notice": {"msg-1"}}, sameOrigin); w.Code != http.StatusForbidden {
		t.Errorf("viewer resolve: %d", w.Code)
	}
	f.issuer.groups = []string{"platform-operators"}
	op, _ := f.signIn()
	if w := f.do("POST", "/notices", []*http.Cookie{op}, url.Values{"kind": {"info"}, "title": {"x"}}, sameOrigin); w.Code != http.StatusForbidden {
		t.Errorf("no CSRF: %d", w.Code)
	}
	if len(f.posted)+len(f.resolved) != 0 {
		t.Fatal("a refused request wrote something")
	}
}
