package githubrate

import (
	"slices"
	"time"
)

// Resets is what a reading keeps of one counter of one installation from pass to pass: the reset
// of each live window of the counter, and whether a line of the installation was written in that
// reset's last minute since, so the reading has had its last-minute chance at it (I6). GitHub keeps
// several windows of one counter at once, so a reading that kept one reset would read the other
// windows' last minutes by chance, and lose up to an interval of their calls. A line that failed
// counts as tried: a reading tried again at once would ask GitHub again in a loop until the reset,
// for as long as GitHub refused. The zero value holds none.
type Resets struct {
	held []heldReset
}

// heldReset is one reset a Resets holds, and whether a line was written in its last minute.
type heldReset struct {
	at    time.Time
	tried bool
}

// near is whether a and b lie within ResetDrift of each other: one window's reset as two answers
// named it.
func near(a, b time.Time) bool {
	return a.Sub(b).Abs() <= ResetDrift
}

// Read takes the resets a line of the installation, written at at, read: the reset of each of
// windows, the counter's live windows (Counter.Windows), and own, the reset the reading's own
// answer named, idle or not, where it is not zero and lies more than ResetDrift from every
// window's reset, so a counter no window holds (an idle installation, or a client with no Counter)
// keeps the reset its reading read. These replace the resets held before; each keeps the tried mark
// of the reset held before that lies nearest it, within ResetDrift, so a reset whose header drifts
// asks for no second last-minute line while another window's reset a few minutes away keeps its
// own mark, and each whose last minute holds at is marked tried.
func (r *Resets) Read(windows []Bucket, own, at time.Time) {
	resets := make([]time.Time, 0, len(windows)+1)
	for _, window := range windows {
		if !window.Reset.IsZero() {
			resets = append(resets, window.Reset)
		}
	}
	if !own.IsZero() && !slices.ContainsFunc(resets, func(reset time.Time) bool { return near(reset, own) }) {
		resets = append(resets, own)
	}
	held := make([]heldReset, 0, len(resets))
	for _, reset := range resets {
		var tried bool
		nearest := ResetDrift + 1
		for _, before := range r.held {
			if distance := before.at.Sub(reset).Abs(); distance <= ResetDrift && distance < nearest {
				nearest, tried = distance, before.tried
			}
		}
		held = append(held, heldReset{at: reset, tried: tried || InLastMinute(at, reset)})
	}
	r.held = held
}

// Tried marks tried each held reset whose last minute holds at: a line written there that read
// nothing, a failed reading's or a refused list's, still had its last-minute chance.
func (r *Resets) Tried(at time.Time) {
	for i := range r.held {
		if InLastMinute(at, r.held[i].at) {
			r.held[i].tried = true
		}
	}
}

// Untried forgets every held reset not after now, and answers those not yet tried in their last
// minute, for NextWithin.
func (r *Resets) Untried(now time.Time) []time.Time {
	r.held = slices.DeleteFunc(r.held, func(held heldReset) bool { return !held.at.After(now) })
	var untried []time.Time
	for _, held := range r.held {
		if !held.tried {
			untried = append(untried, held.at)
		}
	}
	return untried
}

// InLastMinute says whether a line at at is in the last minute of a held reset: the line's
// before_reset.
func (r *Resets) InLastMinute(at time.Time) bool {
	return slices.ContainsFunc(r.held, func(held heldReset) bool { return InLastMinute(at, held.at) })
}

// UntriedInLastMinute says whether at is in the last minute of a held reset not yet tried there,
// so a pass reads that installation first.
func (r *Resets) UntriedInLastMinute(at time.Time) bool {
	return slices.ContainsFunc(r.held, func(held heldReset) bool { return !held.tried && InLastMinute(at, held.at) })
}
