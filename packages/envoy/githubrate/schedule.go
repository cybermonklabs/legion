package githubrate

import (
	"slices"
	"time"
)

// Resets is what a reading keeps of one counter of one installation from pass to pass: the reset
// of each live window of the counter, and whether a line of the installation was written in that
// reset's last minute since, so the reading has had its last-minute chance at it. GitHub keeps
// several windows of one counter at once, so a reading that kept one reset would read the other
// windows' last minutes by chance, and lose up to an interval of their calls. A line that failed
// counts as tried: a reading tried again at once would ask GitHub again in a loop until the reset,
// for as long as GitHub refused. The zero value holds none.
type Resets struct {
	held []heldReset
}

// heldReset is one reset a Resets holds, its Counter window's identity when known, and whether a
// line was written in its last minute.
type heldReset struct {
	at    time.Time
	first time.Time
	tried bool
}

// near is whether a and b lie within ResetDrift of each other: one window's reset as two answers
// named it.
func near(a, b time.Time) bool {
	return a.Sub(b).Abs() <= ResetDrift
}

// Read takes the resets a line of the installation, written at at, read: the reset of each of
// windows, the counter's live windows (Counter.Snapshot), and own, the reset the reading's own
// answer named, idle or not, where it lies more than ResetDrift from every window's reset, so a
// counter no window holds (an idle installation, or a client with no Counter) keeps the reset its
// reading read. These replace the resets held before. Counter windows keep their tried mark by
// first-reset identity, so drift cannot give a nearby window's mark to a new window or lose their
// own, even where the reset held before has passed while the window's latest reset moved past it.
// A reset with no identity keeps the nearest prior mark within ResetDrift of a reset held before
// that has not passed: a window met after a reset has passed is a window of its own. Each whose
// last minute holds at is marked tried. A zero own is a line that did not read the counter, a
// failed probe's: the counter's windows are taken all the same, since an ordinary call may have
// opened one since the last line, and the resets held before that no window holds stay beside
// them, so one failed probe drops no reset the next wake needs; each whose last minute holds at is
// marked tried, as Tried marks them.
func (r *Resets) Read(windows []Window, own, at time.Time) {
	held := make([]heldReset, 0, len(windows)+len(r.held)+1)
	for _, window := range windows {
		if !window.Reset.IsZero() {
			held = append(held, heldReset{at: window.Reset, first: window.first})
		}
	}
	if own.IsZero() {
		for _, before := range r.held {
			if !slices.ContainsFunc(held, func(reset heldReset) bool {
				return near(reset.at, before.at) || (!before.first.IsZero() && reset.first.Equal(before.first))
			}) {
				held = append(held, heldReset{at: before.at, first: before.first})
			}
		}
	} else if !slices.ContainsFunc(held, func(reset heldReset) bool { return near(reset.at, own) }) {
		held = append(held, heldReset{at: own})
	}
	for i := range held {
		reset := &held[i]
		bestDistance := ResetDrift + 1
		for _, before := range r.held {
			if !reset.first.IsZero() && !before.first.IsZero() {
				if reset.first.Equal(before.first) {
					reset.tried = before.tried
					break
				}
				continue
			}
			if !before.at.After(at) {
				continue
			}
			if distance := before.at.Sub(reset.at).Abs(); distance <= ResetDrift && distance < bestDistance {
				bestDistance, reset.tried = distance, before.tried
			}
		}
		reset.tried = reset.tried || InLastMinute(at, reset.at)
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

// Untried answers the held resets after now not yet tried in their last minute, for NextWithin. A
// reset that has passed stays held, answered by none, until the next Read replaces it, so a Counter
// window whose reset moved past it keeps its mark (Read).
func (r *Resets) Untried(now time.Time) []time.Time {
	var untried []time.Time
	for _, held := range r.held {
		if !held.tried && held.at.After(now) {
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
