package supervise

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestAnArchitectsExitWithNothingOpenCountsAsAFailedLaunchAndLaunchesItAgain(t *testing.T) {
	t.Parallel()
	for name, awaits := range map[string]bool{"nothing open": false, "work open": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			h.pace = pacedDeps(wakeRate)
			h.pace(&h.deps)
			h.deps.Limits.LaunchFailures = 3
			h.deps.ExitAwaits = func(context.Context, Claim) (bool, error) { return awaits, nil }
			c := rootClaim()
			h.token = c.Token
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)
			launches := func() int { return len(h.calls("Spawn")) + len(h.calls("Resume")) }
			for exits := 1; exits <= 2; exits++ {
				before := launches()
				h.exit()
				stored := h.store.load(h.token)
				if awaits {
					h.wantState(StateQueued)
					h.advance(wakeInterval + wakePart)
					if stored.Budgets.LaunchFailures != 0 || stored.LastStartFailure != "" || launches() != before {
						t.Fatalf("an exit that leaves work open counted %d failed launches with %q and launched %d times, want none: the work starts the architect",
							stored.Budgets.LaunchFailures, stored.LastStartFailure, launches()-before)
					}
					return
				}
				if stored.Budgets.LaunchFailures != exits || stored.LastStartFailure != UnproductiveExit {
					t.Fatalf("exit %d with nothing open stored %d failed launches with %q, want %d with %q: the count runs on past ready",
						exits, stored.Budgets.LaunchFailures, stored.LastStartFailure, exits, UnproductiveExit)
				}
				h.advance(wakeInterval + wakePart)
				if launches() != before+1 {
					t.Fatalf("exit %d with nothing open launched the architect %d times after its backoff, want once", exits, launches()-before)
				}
				h.relaunched()
			}
		})
	}
}

// unproductiveArchitect stores the issue's architect, whose exit reads what it leaves open from awaits.
func unproductiveArchitect(t *testing.T, awaits func(context.Context, Claim) (bool, error)) (*harness, func() int) {
	h := newBareHarness(t)
	h.pace = pacedDeps(wakeRate)
	h.pace(&h.deps)
	h.deps.Limits.LaunchFailures = 3
	h.deps.ExitAwaits = awaits
	c := rootClaim()
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	return h, func() int { return len(h.calls("Spawn")) + len(h.calls("Resume")) }
}

func TestAnArchitectThatHeldATaskLaunchIsLaunchedAgainAfterAnExitWithNothingOpen(t *testing.T) {
	t.Parallel()
	h, launches := unproductiveArchitect(t, func(context.Context, Claim) (bool, error) { return false, nil })
	var exact atomic.Bool
	h.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return exact.Load(), nil }
	h.start(h.store.load(h.token))
	h.reach(StateReady)
	// Its plan task's launch makes the architect an exact task claim, whose launches a task's start makes.
	exact.Store(true)
	before := launches()
	h.exit()
	if stored := h.store.load(h.token); stored.Budgets.LaunchFailures != 1 || stored.LastStartFailure != UnproductiveExit {
		t.Fatalf("the exit with nothing open stored %d failed launches with %q, want 1 with %q",
			stored.Budgets.LaunchFailures, stored.LastStartFailure, UnproductiveExit)
	}
	h.advance(wakeInterval + wakePart)
	if launches() != before+1 {
		t.Fatalf("the architect was launched %d times after its backoff, want once: no task starts it", launches()-before)
	}
	h.relaunched()
}

func TestAnArchitectsExitWhoseReadFailedIsReadAgainAndLaunchesItAgainWithNothingOpen(t *testing.T) {
	t.Parallel()
	var failing atomic.Bool
	failing.Store(true)
	h, launches := unproductiveArchitect(t, func(context.Context, Claim) (bool, error) {
		if failing.Load() {
			return false, errors.New("the read of the issue failed")
		}
		return false, nil
	})
	h.start(h.store.load(h.token))
	h.reach(StateReady)
	before := launches()
	h.exit()
	h.wantState(StateQueued)
	h.advance(testProbe)
	if stored := h.store.load(h.token); stored.Budgets.LaunchFailures != 0 || launches() != before {
		t.Fatalf("an exit whose reads failed counted %d failed launches and launched %d times, want none yet",
			stored.Budgets.LaunchFailures, launches()-before)
	}
	failing.Store(false)
	h.advance(testProbe)
	h.advance(wakeInterval + wakePart)
	if stored := h.store.load(h.token); stored.Budgets.LaunchFailures != 1 || stored.LastStartFailure != UnproductiveExit {
		t.Fatalf("the read again found nothing open and stored %d failed launches with %q, want 1 with %q",
			stored.Budgets.LaunchFailures, stored.LastStartFailure, UnproductiveExit)
	}
	if launches() != before+1 {
		t.Fatalf("the architect was launched %d times after the read again found nothing open, want once", launches()-before)
	}
	h.relaunched()
}

func TestAnArchitectsExitReadIsResumedAfterRestart(t *testing.T) {
	t.Parallel()
	var readFails atomic.Bool
	readFails.Store(true)
	h, launches := unproductiveArchitect(t, func(context.Context, Claim) (bool, error) {
		if readFails.Load() {
			return false, errors.New("Dispatch is unavailable")
		}
		return false, nil
	})
	h.start(h.store.load(h.token))
	h.reach(StateReady)
	before := launches()
	h.exit()
	h.wantState(StateQueued)
	h.restart()
	h.m.ResumeArchitectExit()
	readFails.Store(false)
	h.advance(testProbe)
	h.advance(wakeInterval + wakePart)
	if got := launches() - before; got != 1 {
		t.Fatalf("the restored claim made %d launches after Dispatch recovered, want one", got)
	}
}

func TestARefusedRelaunchDoesNotResetTheArchitectsConsecutiveEmptyExits(t *testing.T) {
	t.Parallel()
	h, _ := unproductiveArchitect(t, func(context.Context, Claim) (bool, error) { return false, nil })
	h.start(h.store.load(h.token))
	h.reach(StateReady)
	h.rt.ScriptResume(fake.SpawnResult{Err: errors.New("runtime refused the first resume")})
	h.exit()
	h.advance(wakeInterval + wakePart)
	if got := len(h.calls("Resume")); got != 2 {
		t.Fatalf("the runtime saw %d resume attempts, want the refusal and the successful retry", got)
	}
	h.relaunched()
	h.exit()
	// An architect keeps its failed launches through ready (ready), so the refused resume between the exits counts too.
	if got := h.store.load(h.token).Budgets.LaunchFailures; got != 3 {
		t.Fatalf("the second exit with nothing open left %d failed launches, want 3: both exits counted and the refused resume, "+
			"which ready keeps", got)
	}
}
