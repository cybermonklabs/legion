package supervise

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func gatedHarnessOf(t *testing.T, c Claim, held *atomic.Bool) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.deps.CheckProcessStart = func(_ context.Context, c Claim) error {
		if held.Load() {
			return fmt.Errorf("the %s of %s no longer holds its admission: %w", c.Role, c.Issue, ErrLaunchWaits)
		}
		return nil
	}
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func TestASlotGivenToItsIssueTriesTheLaunchTheGateMadeWaitNow(t *testing.T) {
	t.Parallel()
	for _, c := range []Claim{rootClaim(), testerClaim()} {
		t.Run(string(c.Role), func(t *testing.T) {
			t.Parallel()
			var held atomic.Bool
			held.Store(true)
			h := gatedHarnessOf(t, c, &held)
			if err := h.handle(RequestSpawn{Claim: c.Token}); !errors.Is(err, ErrLaunchWaits) {
				t.Fatalf("the spawn the gate refused = %v, want the gate's wait", err)
			}
			h.wantState(StateLaunching)
			h.wantCalls("Spawn", 0)

			held.Store(false)
			h.must(SlotGiven{Claim: c.Token})
			h.advance(0)

			h.wantCalls("Spawn", 1)
			h.wantState(StateLaunching)
			h.wantBudgets(Budgets{})
			h.advance(testProbe)
			h.wantCalls("Spawn", 1)
		})
	}
}

func TestASlotGivenLeavesALaunchHeldForItsFailedLaunchesToItsHour(t *testing.T) {
	t.Parallel()
	h := windowHarnessOf(t, failedWithinTheHour(failureLimit), true)
	h.must(RequestRetry{Claim: h.token})
	wantWaitingOutTheHour(h, 0, epoch.Add(40*time.Minute))

	h.must(SlotGiven{Claim: h.token})
	h.advance(0)

	wantWaitingOutTheHour(h, 0, epoch.Add(40*time.Minute))
}
