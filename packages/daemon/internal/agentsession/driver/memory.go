package driver

import (
	"log/slog"
	"math"
	"os"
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
// then for the largest window of its own routes, or for its window's encoded bytes where those
// need more (an image counts few tokens but all its bytes); a reservation grows as the window does
// and shrinks only when the loop ends. The driver keeps the Go runtime's soft memory limit at what
// it counted, the process's idle allowance and every reservation (memoryAdmission.follow), so the
// collector holds the process to it rather than to twice its live heap.
const (
	// idleMemory is what a driver with no turn running is allowed: the spec's idle target.
	idleMemory = 64 << 20
	// turnFixed and turnPerToken are what one running turn may add to a driver's resident memory at
	// its peak, for a window of a given size in estimated tokens, from the largest of five repeats
	// in A48's build-machine Job at c58bcbfda422 (reports/A-A48-c58b-job.log: split driver, a soft
	// limit of 10 MiB plus 4 MiB a turn), with 5% added. At 200,000 tokens: 176.12 MiB resident
	// with 32 turns, 302.95 with 64 and 490.52 with 112, at most 3.81 MiB a turn beside idleMemory
	// (with 112), 4.00 with the margin. With 112 turns: 428.09 and 490.52 MiB at 100,000 and 200,000
	// tokens, 3.41 and 4.00 MiB a turn with the margin, 6.13 bytes more a turn for each token. With
	// 2,900,000 and 7 a 200,000-token turn reserves 4.10 MiB and a 100,000-token one 3.43, so 109
	// 200,000-token turns fit 512 MiB; the Job's largest peak at 112 such turns, 490.52 MiB with the
	// limit and 500.24 at default collection, is under 512 MiB.
	turnFixed    = 2_900_000
	turnPerToken = 7
	// heldByteMemory is what one running turn may add for each byte its window holds as the log
	// encodes it: turnPerToken over the four bytes a token is estimated at, rounded up.
	heldByteMemory = 2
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

// memoryAdmission is a driver's reservations against its budget, 0 for none, and the sessions waiting
// for room, oldest first. Driver.mu guards it.
type memoryAdmission struct {
	budget, reserved int64
	// beside is what the rest of the process may hold beside the driver's idleMemory
	// (Config.MemoryBeside): the gateway's and the executor's allowance in a process that serves
	// them too.
	beside int64
	// limit sets the Go runtime's soft memory limit (Config.MemoryLimit), nil where the driver sets
	// none: with no budget, or with GOMEMLIMIT in the environment.
	limit   func(int64) int64
	waiting []uuid.UUID
}

// newMemoryAdmission is the admission of a driver with cfg: its budget and, where cfg.MemoryLimit
// is set, the soft memory limit it keeps. With no budget the limit is lifted (math.MaxInt64) and
// stays so. A GOMEMLIMIT in the environment wins: the driver sets no limit and says so, once.
func newMemoryAdmission(cfg Config, logger *slog.Logger) memoryAdmission {
	a := memoryAdmission{budget: cfg.MemoryBudget, beside: cfg.MemoryBeside}
	switch env := os.Getenv("GOMEMLIMIT"); {
	case cfg.MemoryLimit == nil:
	case env != "":
		logger.Info("driver: GOMEMLIMIT is set, so the driver leaves the soft memory limit to it", "GOMEMLIMIT", env)
	case cfg.MemoryBudget == 0:
		cfg.MemoryLimit(math.MaxInt64)
	default:
		a.limit = cfg.MemoryLimit
		a.follow()
	}
	return a
}

// setGCPercent sets the Go collector's percent to cfg.GCPercent with cfg.SetGCPercent, where that
// is set. A GOGC in the environment wins: the driver sets none and says so, once.
func setGCPercent(cfg Config, logger *slog.Logger) {
	switch env := os.Getenv("GOGC"); {
	case cfg.SetGCPercent == nil:
	case env != "":
		logger.Info("driver: GOGC is set, so the driver leaves the GC percent to it", "GOGC", env)
	default:
		cfg.SetGCPercent(cfg.GCPercent)
	}
}

// idle is what the process may hold with no turn running.
func (a *memoryAdmission) idle() int64 {
	return idleMemory + a.beside
}

// follow sets the soft memory limit to what admission counts now: the idle allowance and every
// reservation. Each change of a reservation calls it.
func (a *memoryAdmission) follow() {
	if a.limit != nil {
		a.limit(a.idle() + a.reserved)
	}
}

// admit reserves size for sid when it fits, and reports whether it did; otherwise sid waits, once,
// and queued is true when it starts waiting. A newcomer never passes a waiting session.
func (a *memoryAdmission) admit(sid uuid.UUID, size int64) (admitted, queued bool) {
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
	a.follow()
	return true, false
}

func (a *memoryAdmission) fits(size int64) bool {
	return a.idle()+a.reserved+size <= a.budget
}

// forget drops sid from the waiting sessions: another driver holds it now.
func (a *memoryAdmission) forget(sid uuid.UUID) {
	a.waiting = slices.DeleteFunc(a.waiting, func(w uuid.UUID) bool { return w == sid })
}

// resize changes a reservation of from to to: a loop's start, growth or end.
func (a *memoryAdmission) resize(from, to int64) {
	a.reserved += to - from
	a.follow()
}

// take answers the waiting sessions that fit, oldest first, each reserved size.
func (a *memoryAdmission) take(size int64) []uuid.UUID {
	var start []uuid.UUID
	for len(a.waiting) > 0 && a.fits(size) {
		start = append(start, a.waiting[0])
		a.waiting = a.waiting[1:]
		a.reserved += size
	}
	if len(start) > 0 {
		a.follow()
	}
	return start
}

// deploymentWindow is the largest context window the deployment's catalog gives, unknownWindow
// where it lists a model with none, or none at all.
func deploymentWindow(d agentdef.Deployment) int {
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

// reservedWindow is the window a session is reserved for once its routes are known: the largest of
// theirs, unknownWindow for a route whose catalog entry gives none, and the deployment's largest
// for a session with no route.
func (s *session) reservedWindow() int {
	window := 0
	for _, r := range s.routes {
		w := r.Entry.ContextWindow
		if w <= 0 {
			w = unknownWindow
		}
		window = max(window, w)
	}
	if window == 0 {
		return s.d.window
	}
	return window
}

// reservation is what the session's turn needs reserved now: for its routes' windows, or for the
// bytes its window holds where those need more.
func (s *session) reservation() int64 {
	return max(turnMemory(s.reservedWindow()), turnFixed+heldByteMemory*int64(s.window.Bytes()))
}

// grow raises the session's reservation to what it needs now, when that is more: a checkpoint can
// change its routes, and an appended event its bytes. Growing starts no waiting session, and the
// reservation shrinks only when the loop ends.
func (s *session) grow() {
	if s.entry == nil {
		return
	}
	want := s.reservation()
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	if want > s.entry.reserved {
		s.d.memory.resize(s.entry.reserved, want)
		s.entry.reserved = want
	}
}
