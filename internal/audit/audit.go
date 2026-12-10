// Package audit keeps the most recent audit lines in memory, so the admin
// panel can show them without a database. The container log stays the
// record; this is only a window onto it since the last start.
package audit

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"
)

// Entry is one audit line: a log record that carried "audit": true.
type Entry struct {
	Time    time.Time
	Message string
	Attrs   map[string]string
}

// Ring holds the last N entries.
type Ring struct {
	mu   sync.Mutex
	buf  []Entry
	next int
	full bool
}

// NewRing keeps up to size entries.
func NewRing(size int) *Ring { return &Ring{buf: make([]Entry, size)} }

func (r *Ring) add(e Entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf[r.next] = e
	r.next = (r.next + 1) % len(r.buf)
	if r.next == 0 {
		r.full = true
	}
}

// Entries returns the kept entries, newest first.
func (r *Ring) Entries() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Entry
	if r.full {
		out = append(out, r.buf[r.next:]...)
	}
	out = append(out, r.buf[:r.next]...)
	slices.Reverse(out)
	return out
}

// Handler passes every record on to next and copies audit records into the
// ring.
type Handler struct {
	next  slog.Handler
	ring  *Ring
	attrs []slog.Attr
	group string
}

// NewHandler wraps next.
func NewHandler(next slog.Handler, ring *Ring) *Handler { return &Handler{next: next, ring: ring} }

func (h *Handler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	attrs := map[string]string{}
	isAudit := false
	add := func(a slog.Attr) bool {
		if a.Key == "audit" {
			isAudit = a.Value.Kind() == slog.KindBool && a.Value.Bool()
			return true
		}
		key := a.Key
		if h.group != "" {
			key = h.group + "." + key
		}
		attrs[key] = fmt.Sprint(a.Value.Resolve().Any())
		return true
	}
	for _, a := range h.attrs {
		add(a)
	}
	r.Attrs(add)
	if isAudit {
		h.ring.add(Entry{Time: r.Time, Message: r.Message, Attrs: attrs})
	}
	return h.next.Handle(ctx, r)
}

func (h *Handler) WithAttrs(as []slog.Attr) slog.Handler {
	c := *h
	c.next = h.next.WithAttrs(as)
	c.attrs = append(slices.Clone(h.attrs), as...)
	return &c
}

func (h *Handler) WithGroup(name string) slog.Handler {
	c := *h
	c.next = h.next.WithGroup(name)
	if c.group != "" {
		name = c.group + "." + name
	}
	c.group = name
	return &c
}
