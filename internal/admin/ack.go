package admin

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/bitsandbricks-ch/plumb/internal/alertmanager"
)

// ackChoices are the same durations as the Discord Ack buttons.
var ackChoices = []string{"1h", "4h", "24h"}

var ackDurations = map[string]time.Duration{"1h": time.Hour, "4h": 4 * time.Hour, "24h": 24 * time.Hour}

// alertTable is what the alert-table template gets.
type alertTable struct {
	Rows      []alertRow
	CanAck    bool
	CSRF      string
	Durations []string
}

// ack silences exactly one firing alert. The form names it only by
// fingerprint: the labels come from Alertmanager, never from the browser, so
// a forged form can't widen the silence.
func (s *Server) ack(w http.ResponseWriter, r *http.Request, sess session) {
	u := sess.user
	fail := func(code int, text string) {
		s.render(w, code, "message", page{User: &u, CSRF: sess.csrf, Title: "Ack failed", Text: text, Link: "/alerts", LinkText: "Back to alerts"})
	}
	choice := r.PostFormValue("duration")
	dur, ok := ackDurations[choice]
	if !ok {
		fail(http.StatusBadRequest, "Pick 1h, 4h or 24h.")
		return
	}
	fp := r.PostFormValue("alert")
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	alert, err := s.firingAlert(ctx, fp)
	if err != nil {
		fail(http.StatusConflict, err.Error())
		return
	}
	matchers := make([]alertmanager.Matcher, 0, len(alert.Labels))
	for _, k := range slices.Sorted(maps.Keys(alert.Labels)) {
		matchers = append(matchers, alertmanager.Matcher{Name: k, Value: alert.Labels[k], IsEqual: true})
	}
	start := s.now()
	end := start.Add(dur)
	id, err := s.src.CreateSilence(ctx, alertmanager.Silence{
		Matchers: matchers, StartsAt: start, EndsAt: end,
		CreatedBy: u.Name + " (admin via Plumb)",
		Comment:   fmt.Sprintf("Acked in the Plumb admin panel by %s for %s", u.Name, choice),
	})
	if err != nil {
		s.opt.Log.Error("ack failed", "audit", true, "via", "admin", "user", u.Name, "user_id", u.ID, "labels", alert.Labels, "err", err)
		fail(http.StatusBadGateway, "Alertmanager said: "+truncate(err.Error(), 300))
		return
	}
	s.opt.Log.Info("ack", "audit", true, "via", "admin", "user", u.Name, "user_id", u.ID, "labels", alert.Labels, "until", end, "silence", id)
	// Post, redirect, get: a reload doesn't ack twice. Same site, so the
	// Strict session cookie comes along.
	http.Redirect(w, r, "/alerts", http.StatusSeeOther)
}

// firingAlert finds the alert with this fingerprint, if it still fires and
// nothing silences or inhibits it.
func (s *Server) firingAlert(ctx context.Context, fp string) (alertmanager.ActiveAlert, error) {
	if fp == "" {
		return alertmanager.ActiveAlert{}, fmt.Errorf("no alert named")
	}
	list, err := s.src.Alerts(ctx)
	if err != nil {
		return alertmanager.ActiveAlert{}, fmt.Errorf("alertmanager: %s", truncate(err.Error(), 200))
	}
	for _, a := range list {
		if a.Fingerprint != fp {
			continue
		}
		if len(a.Status.SilencedBy) > 0 || len(a.Status.InhibitedBy) > 0 {
			return a, fmt.Errorf("that alert is already silenced or inhibited")
		}
		if len(a.Labels) == 0 {
			// A silence without matchers would mute everything.
			return a, fmt.Errorf("that alert has no labels to match")
		}
		return a, nil
	}
	return alertmanager.ActiveAlert{}, fmt.Errorf("that alert is no longer firing")
}
