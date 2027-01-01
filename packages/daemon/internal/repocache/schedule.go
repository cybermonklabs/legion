package repocache

import (
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// fetchSchedule decides when the cache fetches from GitHub. A push notice or a reader
// naming a tip the cache lacks owes a fetch, which starts once refresh has passed since
// the last fetch began, so the cache never fetches more often than a fixed refresh timer
// would. With nothing owed, the backstop fetches backstop after the last fetch began, for
// a notice that was lost. Main's timer started once the first fetch ended, so the first
// fetch's turn is counted from its end. Between fetches, upkeep comes every refresh, as
// the fixed timer's turns did, and asks nothing of GitHub.
type fetchSchedule struct {
	refresh, backstop time.Duration
	clock             clock.Clock
	wake              chan struct{}

	mu       sync.Mutex
	owed     bool
	running  bool
	ended    bool
	began    time.Time
	spaced   time.Time
	finished time.Time
	tended   time.Time
	change   chan struct{}
}

func newFetchSchedule(refresh, backstop time.Duration, clk clock.Clock) *fetchSchedule {
	return &fetchSchedule{refresh: refresh, backstop: max(backstop, refresh), clock: clk, wake: make(chan struct{}, 1), change: make(chan struct{})}
}

// owe owes a fetch. It wakes the serve loop only when nothing was owed: while a fetch is
// owed, the time it is due does not change.
func (s *fetchSchedule) owe() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oweLocked()
}

func (s *fetchSchedule) oweLocked() {
	if s.owed {
		return
	}
	s.owed = true
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// oweIdle owes a fetch unless one runs. A running fetch ends with a change, and a reader
// waiting on it asks again then, so it owes a fetch only if that one did not bring its tip.
func (s *fetchSchedule) oweIdle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		s.oweLocked()
	}
}

func (s *fetchSchedule) due() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dueLocked()
}

func (s *fetchSchedule) dueLocked() time.Time {
	if s.owed {
		return s.spaced.Add(s.refresh)
	}
	return s.spaced.Add(s.backstop)
}

// next returns when the serve loop takes its next turn and whether that turn fetches.
// Upkeep comes refresh after the last fetch or upkeep began, and takes the turn only when
// it comes strictly before the fetch due, so an owed or failed fetch, due refresh after
// it began, is never put off by it.
func (s *fetchSchedule) next() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fetchAt, upkeepAt := s.dueLocked(), s.spaced.Add(s.refresh)
	if s.tended.After(s.spaced) {
		upkeepAt = s.tended.Add(s.refresh)
	}
	if upkeepAt.Before(fetchAt) {
		return upkeepAt, false
	}
	return fetchAt, true
}

// tend records that upkeep began.
func (s *fetchSchedule) tend() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tended = s.clock.Now()
}

func (s *fetchSchedule) begin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.began, s.owed, s.running = s.clock.Now(), false, true
	if s.ended {
		s.spaced = s.began
	}
}

// end records the end of the fetch that began last. A failed fetch stays owed, so it is
// tried again after refresh, as the fixed timer did. The first fetch counts as finished
// at its end, where main's timer started, so a reader is not held for a fetch that the
// schedule does not yet allow.
func (s *fetchSchedule) end(ok bool) {
	s.mu.Lock()
	s.finished, s.running = s.began, false
	if !s.ended {
		s.spaced, s.ended = s.clock.Now(), true
		s.finished = s.spaced
	}
	s.owed = s.owed || !ok
	s.mu.Unlock()
	s.changed()
}

// now reads the schedule's clock, for a reader to give current as the time it asked.
func (s *fetchSchedule) now() time.Time { return s.clock.Now() }

// current reports whether the last fetch that ended began within refresh, when the
// clone is no staler than a fixed refresh timer would leave it, or began at or after
// asked, when it is the fetch a reader that asked then waited for. It also returns a
// channel that closes at the next change.
func (s *fetchSchedule) current(asked time.Time) (bool, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended && (!s.clock.Now().After(s.finished.Add(s.refresh)) || !s.finished.Before(asked)), s.change
}

func (s *fetchSchedule) changed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.change)
	s.change = make(chan struct{})
}
