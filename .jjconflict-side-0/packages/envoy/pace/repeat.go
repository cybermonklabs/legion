// Package pace times the line with which a serving process names a store it needs and the hub lacks.
package pace

import "time"

// MissingStoreLine is the longest that a serving process goes between two such lines, where the
// loop that needs the store passes that often: an alert finds a store that stays missing by them.
const MissingStoreLine = time.Minute

// Repeat paces the line while the store is missing: at the first pass that finds it missing, and
// then so that no two lines are further apart than MissingStoreLine, or at each pass where the
// loop's passes are. Its zero value is ready to use.
type Repeat struct {
	last time.Time
}

// Due says whether the pass at now writes the line, and takes it as written where it does. next is
// how long after now the loop's next pass comes: a line that would wait for it past
// MissingStoreLine is written now.
func (r *Repeat) Due(now time.Time, next time.Duration) bool {
	if !r.last.IsZero() && now.Sub(r.last)+next <= MissingStoreLine {
		return false
	}
	r.last = now
	return true
}

// End says the store is not missing any more, so the first pass that finds it missing again writes
// the line.
func (r *Repeat) End() { r.last = time.Time{} }
