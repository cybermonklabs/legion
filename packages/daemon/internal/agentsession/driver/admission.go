package driver

import (
	"slices"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
)

// A driver holds a session only while it has work, and a running turn holds its window decoded,
// the encoded prefix of its requests, and its model calls' requests and replies: what a driver
// holds follows how many turns it runs at once and how large their windows are. Config.MemoryBudget
// bounds that. The driver takes a session's lease only when the session's reservation fits beside
// those of the sessions it holds; one that does not fit waits in the log, where another driver can
// take it, and this driver takes the waiting sessions, in the order they came, as reservations end.
// A session is reserved for the largest window of the deployment until its definition is read,
// then for the largest window of its own routes.
const (
	// idleMemory is what a driver with no turn running is allowed: the spec's idle target.
	idleMemory = 64 << 20
	// turnFixed and turnPerToken are what one running turn may add to a driver's resident memory at
	// its peak, for a window of a given size in estimated tokens. A40's worker run at bd511af501a9
	// (default collection, split driver, 200,000 tokens) peaked at 368.9 MiB resident with 32 turns
	// and 630.7 MiB with 64, so 48 such turns fill 512 MiB: 9.33 MiB each beside idleMemory. One
	// process with 112 turns grew 24.9 bytes more per token from 30,000 to 200,000 tokens.
	turnFixed    = 4_780_000
	turnPerToken = 25
	// unknownWindow is the window reserved for a model whose catalog entry gives none.
	unknownWindow = 200_000
)

// turnMemory is the reservation of a turn whose window holds up to window tokens.
func turnMemory(window int) int64 {
	if window <= 0 {
		window = unknownWindow
	}
	return turnFixed + int64(window)*turnPerToken
}

// admission is a driver's reservations against its budget, 0 for none, and the sessions waiting
// for room, oldest first. Driver.mu guards it.
type admission struct {
	budget, reserved int64
	waiting          []uuid.UUID
}

// admit reserves size for sid when it fits, and reports whether it did; otherwise sid waits, once,
// and queued is true when it starts waiting. A newcomer never passes a waiting session.
func (a *admission) admit(sid uuid.UUID, size int64) (admitted, queued bool) {
	if a.budget > 0 {
		if slices.Contains(a.waiting, sid) {
			return false, false
		}
		if len(a.waiting) > 0 || !a.fits(size) {
			a.waiting = append(a.waiting, sid)
			return false, true
		}
	}
	a.reserved += size
	return true, false
}

func (a *admission) fits(size int64) bool {
	return idleMemory+a.reserved+size <= a.budget
}

// resize changes a reservation of from to to.
func (a *admission) resize(from, to int64) {
	a.reserved += to - from
}

// take answers the waiting sessions that fit, oldest first, each reserved size.
func (a *admission) take(size int64) []uuid.UUID {
	var start []uuid.UUID
	for len(a.waiting) > 0 && a.fits(size) {
		start = append(start, a.waiting[0])
		a.waiting = a.waiting[1:]
		a.reserved += size
	}
	return start
}

// largestWindow is the largest context window the deployment's catalog gives, unknownWindow where
// it lists a model with none, or none at all.
func largestWindow(d agentdef.Deployment) int {
	window, unknown := 0, false
	for _, p := range d.Providers {
		for _, m := range p.Models {
			window = max(window, m.ContextWindow)
			unknown = unknown || m.ContextWindow <= 0
		}
	}
	if unknown || window == 0 {
		window = max(window, unknownWindow)
	}
	return window
}

// reservedWindow is the window a session is reserved for once its routes are known: the largest
// of theirs, or the deployment's largest where a route's catalog entry gives none.
func (s *session) reservedWindow() int {
	window := 0
	for _, r := range s.routes {
		if r.Entry.ContextWindow <= 0 {
			return s.d.window
		}
		window = max(window, r.Entry.ContextWindow)
	}
	if window == 0 {
		return s.d.window
	}
	return window
}
