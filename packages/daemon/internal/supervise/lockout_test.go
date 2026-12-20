package supervise

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// streamLockOut stands in for the worker stream's lock-out of testToken, as the daemon reads it:
// held until released, then ended at the release, its age read on the machine's clock.
type streamLockOut struct {
	clock Clock
	mu    sync.Mutex
	held  bool
	newer uint64
	ended time.Time
}

func lockOutOf(h *harness, held bool) *streamLockOut {
	s := &streamLockOut{clock: h.clock, held: held}
	h.deps.LockedOut = s.read
	return s
}

func (s *streamLockOut) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = true
}

func (s *streamLockOut) release(newer uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held, s.newer, s.ended = false, newer, s.clock.Now()
}

func (s *streamLockOut) read(token claim.Token, generation uint64) (bool, time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if token != testToken {
		return false, 0, false
	}
	if s.held || s.ended.IsZero() || s.newer != generation {
		return s.held, 0, false
	}
	return false, s.clock.Now().Sub(s.ended), true
}

func TestALockedOutLaunchIsChargedNothingAndNotRelaunched(t *testing.T) {
	h := newBareHarness(t)
	lockOut := lockOutOf(h, true)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.launch()
	generation := h.generation()

	for elapsed := time.Duration(0); elapsed < deadline+10*time.Minute; elapsed += testBoot {
		h.advance(testBoot)
	}

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	if h.generation() != generation {
		t.Fatalf("generation = %d, want the locked-out launch %d kept", h.generation(), generation)
	}
	h.wantCalls("Spawn", 1)
	h.wantCalls("Suspend", 0)
	h.wantCalls("Release", 0)

	h.advance(testBoot)
	h.wantBudgets(Budgets{})
	lockOut.release(generation)
	h.advance(deadline - time.Nanosecond)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	h.wantCalls("Suspend", 0)
	h.advance(time.Nanosecond)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Suspend", 1)
	h.wantCalls("Spawn", 2)
}

// However briefly the lock-out held and whether or not a deadline saw it, the launch gets its
// whole window from the older connection's close, and is charged once that window has passed.
func TestALaunchReleasedFromALockOutHasItsWholeWindowFromTheRelease(t *testing.T) {
	for _, tc := range []struct {
		name string
		// heldDeadlines is how many deadlines fire while the lock-out holds.
		heldDeadlines int
	}{
		{"a lock-out no deadline saw", 0},
		{"a lock-out a deadline held", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			lockOut := lockOutOf(h, false)
			c := queuedClaim()
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.launch()
			generation := h.generation()
			lockOut.hold()
			h.advance(time.Duration(tc.heldDeadlines) * deadline)
			h.wantBudgets(Budgets{})

			h.advance(deadline - time.Nanosecond)
			lockOut.release(generation)
			h.advance(time.Nanosecond)
			h.wantBudgets(Budgets{})
			h.advance(deadline - 2*time.Nanosecond)
			h.wantState(StateLaunching)
			h.wantBudgets(Budgets{})
			if h.generation() != generation {
				t.Fatalf("generation = %d, want the released launch %d kept through its window", h.generation(), generation)
			}
			h.wantCalls("Suspend", 0)

			h.advance(time.Nanosecond)
			h.wantBudgets(Budgets{LaunchFailures: 1})
			h.wantCalls("Suspend", 1)
		})
	}
}

func TestALockOutOfAnEarlierGenerationGivesALaunchNoMoreTime(t *testing.T) {
	h := newBareHarness(t)
	lockOut := lockOutOf(h, false)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.launch()
	h.advance(deadline - time.Nanosecond)
	lockOut.release(h.generation() - 1)
	h.advance(time.Nanosecond)
	h.wantBudgets(Budgets{LaunchFailures: 1})
}

func TestASuspensionHeldOverALockedOutLaunchStillEndsAtItsDeadline(t *testing.T) {
	h := newHarness(t)
	suspendedBy(h, SuspendedByDaemon)
	lockOut := &streamLockOut{clock: h.clock, held: true}
	h.m.deps.LockedOut = lockOut.read
	h.must(RequestRuleResume{Claim: h.token, Reason: "it owns its issue's phase"})
	if err := h.handle(RequestSuspend{Claim: h.token, Reason: "the operator suspended it", By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("operator suspend during launch = %v, want ErrSuspendHeld", err)
	}
	generation := h.generation()

	h.advance(deadline - time.Nanosecond)
	h.wantState(StateLaunching)
	h.wantCalls("Suspend", 1)
	h.advance(time.Nanosecond)

	h.wantState(StateSuspended)
	if got := h.claim(); got.SuspendedBy != SuspendedByOperator || got.SuspensionHeld {
		t.Fatalf("after the deadline %+v, want the completed operator suspension", got)
	}
	h.wantBudgets(Budgets{})
	if h.generation() != generation {
		t.Fatalf("generation = %d, want the operator-suspended launch %d kept", h.generation(), generation)
	}
	h.wantCalls("Resume", 1)
	h.wantCalls("Suspend", 2)
}

func TestAnOlderGenerationsCloseIsNotTheClaimsClose(t *testing.T) {
	for _, tc := range []struct {
		name       string
		generation uint64
		probes     int
	}{
		{"an older generation", 2, 0},
		{"the current generation", 3, 1},
		{"an unknown generation", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := queuedClaim()
			c.Generation = 2
			h := newHarnessOf(t, c)
			h.reach(StateIdle)
			if h.generation() != 3 {
				t.Fatalf("premise: generation = %d, want 3", h.generation())
			}
			probes := len(h.calls("Probe"))

			h.must(StreamClosed{Claim: h.token, Generation: tc.generation})

			h.wantState(StateIdle)
			h.wantBudgets(Budgets{})
			if got := len(h.calls("Probe")) - probes; got != tc.probes {
				t.Fatalf("the connection's close probed the claim %d times, want %d", got, tc.probes)
			}
		})
	}
}
