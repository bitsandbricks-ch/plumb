package admin

import (
	"context"
	"net/http"
	"time"
)

// NoticeForm is a notice as typed in the panel: the same fields and the same
// checks as Discord's /notice.
type NoticeForm struct {
	Kind, Title, Details, Services, Start, Duration string
}

// noticeView is what the notice template gets.
type noticeView struct {
	noticeRow
	CanResolve bool
	CSRF       string
}

func (s *Server) noticesOn() bool {
	return s.opt.Notices && s.src.PostNotice != nil && s.src.ResolveNotice != nil
}

func (s *Server) canNotice(sess session) bool {
	return s.noticesOn() && sess.user.Role >= RoleOperator
}

// by is how the panel signs a notice in Discord.
func by(u User) string { return u.Name + " (admin)" }

func (s *Server) postNotice(w http.ResponseWriter, r *http.Request, sess session) {
	u := sess.user
	form := NoticeForm{
		Kind: r.PostFormValue("kind"), Title: r.PostFormValue("title"), Details: r.PostFormValue("details"),
		Services: r.PostFormValue("services"), Start: r.PostFormValue("start"), Duration: r.PostFormValue("duration"),
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	n, err := s.src.PostNotice(ctx, form, by(u))
	if err != nil {
		s.render(w, http.StatusBadRequest, "message", page{User: &u, CSRF: sess.csrf, Title: "Notice not posted", Text: capitalize(truncate(err.Error(), 300)) + ".", Link: "/notices", LinkText: "Back to notices"})
		return
	}
	s.opt.Log.Info("notice", "audit", true, "via", "admin", "user", u.Name, "user_id", u.ID, "kind", n.Kind, "title", n.Title, "start", n.Start, "end", n.End)
	http.Redirect(w, r, "/notices", http.StatusSeeOther)
}

func (s *Server) resolveNotice(w http.ResponseWriter, r *http.Request, sess session) {
	u := sess.user
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	// Only Plumb's own recent notice messages can be found by this ID.
	n, err := s.src.ResolveNotice(ctx, r.PostFormValue("notice"), by(u))
	if err != nil {
		s.render(w, http.StatusConflict, "message", page{User: &u, CSRF: sess.csrf, Title: "Notice not resolved", Text: capitalize(truncate(err.Error(), 300)) + ".", Link: "/notices", LinkText: "Back to notices"})
		return
	}
	s.opt.Log.Info("notice resolved", "audit", true, "via", "admin", "user", u.Name, "user_id", u.ID, "title", n.Title)
	http.Redirect(w, r, "/notices", http.StatusSeeOther)
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	if r[0] >= 'a' && r[0] <= 'z' {
		r[0] -= 'a' - 'A'
	}
	return string(r)
}
