package driver

import (
	"log/slog"
	"math"
	"os"
	"slices"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/agentdef"
)

const (
	idleMemory     = 64 << 20
	turnFixed      = 2_900_000
	turnPerToken   = 7
	heldByteMemory = 2
	unknownWindow  = 200_000
)

func turnMemory(window int) int64 {
	if window <= 0 {
		window = unknownWindow
	}
	return turnFixed + int64(window)*turnPerToken
}

type memoryAdmission struct {
	budget, reserved int64
	beside           int64
	limit            func(int64) int64
	waiting          []uuid.UUID
}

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

func setGCPercent(cfg Config, logger *slog.Logger) {
	switch env := os.Getenv("GOGC"); {
	case cfg.SetGCPercent == nil:
	case env != "":
		logger.Info("driver: GOGC is set, so the driver leaves the GC percent to it", "GOGC", env)
	default:
		cfg.SetGCPercent(cfg.GCPercent)
	}
}

func (a *memoryAdmission) idle() int64 {
	return idleMemory + a.beside
}

func (a *memoryAdmission) follow() {
	if a.limit != nil {
		a.limit(a.idle() + a.reserved)
	}
}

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

func (a *memoryAdmission) forget(sid uuid.UUID) {
	a.waiting = slices.DeleteFunc(a.waiting, func(w uuid.UUID) bool { return w == sid })
}

func (a *memoryAdmission) resize(from, to int64) {
	a.reserved += to - from
	a.follow()
}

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

func (s *session) reservation() int64 {
	return max(turnMemory(s.reservedWindow()), turnFixed+heldByteMemory*int64(s.window.Bytes()))
}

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
