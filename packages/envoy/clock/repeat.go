package clock

import "time"

// Repeat paces a line that a loop writes while the state it reports lasts: at the state's first
// pass, and then so that no two lines are further apart than Every, or at each pass where the
// loop's passes are.
type Repeat struct {
	Every time.Duration
	last  time.Time
}

// Due says whether the pass at now writes the line, and takes it as written where it does. next is
// how long after now the loop's next pass comes: a line that would wait for it past Every is
// written now.
func (r *Repeat) Due(now time.Time, next time.Duration) bool {
	if !r.last.IsZero() && now.Sub(r.last)+next <= r.Every {
		return false
	}
	r.last = now
	return true
}

// End says the state ended, so the first pass of its next one writes the line.
func (r *Repeat) End() { r.last = time.Time{} }
