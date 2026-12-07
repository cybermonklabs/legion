package githubrate

import (
	"maps"
	"time"
)

// KeepEndedWindows makes the Counter keep each window that ends, with its reset and its final own
// calls and writes, until Fill takes it, as githubmeter's Counter does so that a line carries
// every call made between its installation's last line and a reset. A Counter it is not called on
// keeps none, so nothing builds up in a program that writes no ended window.
func (c *Counter) KeepEndedWindows() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keepEnded = true
}

// EndedWindow is one window of a counter whose reset passed: that reset, and the own calls and
// content writes the Counter counted in it by caller kind, as they stood when it ended.
type EndedWindow struct {
	Reset          time.Time
	Own, OwnWrites map[string]int
}

// end notes the end of key's window, counts, where its reset has passed by now and its end is not
// noted yet, and keeps it among the ended windows where the Counter keeps them
// (KeepEndedWindows), with the calls and writes it counted, which no later answer adds to. The
// caller holds c.mu.
func (c *Counter) end(key window, counts *counted, now time.Time) {
	if counts == nil || counts.ended || counts.reset.IsZero() || now.Before(counts.reset) {
		return
	}
	counts.ended = true
	if c.keepEnded {
		c.ended[key] = append(c.ended[key], EndedWindow{Reset: counts.reset, Own: maps.Clone(counts.byKind), OwnWrites: maps.Clone(counts.writes)})
	}
}

// Fill puts the Counter's counts of installation on r, its line, whether or not r's reading
// failed (Error), so every line carries them: each counter's own calls and content writes in its
// established window (Own, OwnWrites), the reset of that window where those counts are not empty,
// as GitHub's answers to the counted calls named it and never the reset a reading read (OwnReset),
// and the windows that ended since the installation's last Fill, oldest first, a window whose
// reset has passed by now with no call since among them, which this line takes and the Counter
// forgets (Ended), none where it keeps no ended window (KeepEndedWindows). It leaves GitHub's
// quota on r as it was. githubmeter fills every line it writes.
func (c *Counter) Fill(installation string, r *Reading) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.fill(window{installation: installation, counter: Core}, &r.Core, now)
	c.fill(window{installation: installation, counter: GraphQL}, &r.GraphQL, now)
}

// fill is Fill of one counter. The caller holds c.mu.
func (c *Counter) fill(key window, b *Bucket, now time.Time) {
	c.end(key, c.counts[key], now)
	b.Ended = c.ended[key]
	delete(c.ended, key)
	counts := ownCounts(c.live(key, now))
	b.Own, b.OwnWrites, b.OwnReset = counts.Own, counts.OwnWrites, counts.OwnReset
}
