package audit

import (
	"bytes"
	"io"
	"log/slog"
	"testing"
)

func TestHandlerKeepsOnlyAuditLines(t *testing.T) {
	var out bytes.Buffer
	ring := NewRing(3)
	log := slog.New(NewHandler(slog.NewJSONHandler(&out, nil), ring))

	log.Info("startup")
	log.Info("ack", "audit", true, "user", "mike", "user_id", "1")
	log.With("via", "admin").Info("notice", "audit", true, "title", "Upgrade")
	log.Info("not audit", "audit", false)

	got := ring.Entries()
	if len(got) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(got), got)
	}
	if got[0].Message != "notice" || got[0].Attrs["via"] != "admin" || got[0].Attrs["title"] != "Upgrade" {
		t.Errorf("newest entry = %+v", got[0])
	}
	if got[1].Attrs["user"] != "mike" {
		t.Errorf("older entry = %+v", got[1])
	}
	if !bytes.Contains(out.Bytes(), []byte(`"msg":"startup"`)) {
		t.Error("records must still reach the log")
	}
}

func TestRingWraps(t *testing.T) {
	ring := NewRing(2)
	log := slog.New(NewHandler(slog.NewJSONHandler(io.Discard, nil), ring))
	for _, m := range []string{"a", "b", "c"} {
		log.Info(m, "audit", true)
	}
	got := ring.Entries()
	if len(got) != 2 || got[0].Message != "c" || got[1].Message != "b" {
		t.Fatalf("got %+v", got)
	}
}
