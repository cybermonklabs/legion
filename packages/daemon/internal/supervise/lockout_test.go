package supervise

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestALockedOutLaunchIsChargedNothingAndNotRelaunched(t *testing.T) {
	h := newBareHarness(t)
	var locked atomic.Bool
	locked.Store(true)
	h.deps.LockedOut = func(token claim.Token) bool { return token == testToken && locked.Load() }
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
	locked.Store(false)
	h.advance(deadline - time.Nanosecond)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	h.wantCalls("Suspend", 0)
	h.advance(time.Nanosecond)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Suspend", 1)
	h.wantCalls("Spawn", 2)
}

func TestASuspensionHeldOverALockedOutLaunchStillEndsAtItsDeadline(t *testing.T) {
	h := newHarness(t)
	suspendedBy(h, SuspendedByDaemon)
	h.m.deps.LockedOut = func(token claim.Token) bool { return token == h.token }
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
