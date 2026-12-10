package statuspage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"io"
	"sort"
	"time"
)

// The Atom feed lists the written notices (maintenance and incidents),
// open ones and those that ended in the last 14 days. Detected outages
// are left out: they are already on the page and would make the feed noisy.

type atomFeed struct {
	XMLName xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	Title   string      `xml:"title"`
	ID      string      `xml:"id"`
	Updated string      `xml:"updated"`
	Link    atomLink    `xml:"link"`
	Entries []atomEntry `xml:"entry"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
}

type atomEntry struct {
	Title   string `xml:"title"`
	ID      string `xml:"id"`
	Updated string `xml:"updated"`
	Summary string `xml:"summary,omitempty"`
}

func (c *Checker) writeFeed(w io.Writer) error {
	now := c.now()
	c.mu.RLock()
	notices := append([]Notice(nil), c.notices...)
	c.mu.RUnlock()

	base := "/"
	if c.opt.Host != "" {
		base = "https://" + c.opt.Host + "/"
	}
	f := atomFeed{Title: c.opt.Title, ID: "urn:plumb:status:" + c.opt.Title, Updated: now.UTC().Format(time.RFC3339), Link: atomLink{Href: base}}
	since := now.AddDate(0, 0, -incidentDays)
	sort.Slice(notices, func(i, j int) bool { return notices[i].Start.After(notices[j].Start) })
	for _, n := range notices {
		if n.Kind == "info" || (!n.End.IsZero() && n.End.Before(since)) {
			continue
		}
		h := sha256.Sum256([]byte(n.Kind + "\x00" + n.Title + "\x00" + n.Start.UTC().Format(time.RFC3339)))
		updated := n.Start
		if !n.End.IsZero() && !n.End.After(now) {
			updated = n.End
		}
		f.Entries = append(f.Entries, atomEntry{
			Title:   kindLabels[n.Kind] + ": " + n.Title,
			ID:      "urn:plumb:notice:" + hex.EncodeToString(h[:12]),
			Updated: updated.UTC().Format(time.RFC3339),
			Summary: span(n.Start, n.End, now, c.opt.Location) + "\n" + n.Body,
		})
	}
	if _, err := io.WriteString(w, xml.Header); err != nil {
		return err
	}
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	return enc.Encode(f)
}
