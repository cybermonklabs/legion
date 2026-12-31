package supervise

import (
	"context"
	"testing"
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
