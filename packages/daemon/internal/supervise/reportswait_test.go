package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

var reportsWait = fake.SpawnResult{Err: errors.Join(errors.New("the report r1 of the run before has no answer of Dispatch yet"), runtime.ErrReportsWait)}

func TestALaunchThatWaitsForAReportOfTheRunBeforeChargesNothingAndRunsLater(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rt.ScriptSpawn(reportsWait, reportsWait)
	if err := h.handle(RequestSpawn{Claim: testToken}); !errors.Is(err, ErrLaunchWaits) || !errors.Is(err, runtime.ErrReportsWait) {
		t.Fatalf("the launch answered %v, want a wait that names the report", err)
	}
	h.wantState(StateLaunching)
	h.advance(testProbe)
	h.wantCalls("Spawn", 2)
	h.wantBudgets(Budgets{})
	h.advance(testProbe)
	h.wantCalls("Spawn", 3)
	if c := h.claim(); c.Locator == nil {
		t.Fatalf("the claim is %s without a process after the report has its answer", c.State)
	}
}

func TestATaskStartThatWaitsForAReportOfTheRunBeforeIsHeldAndChargesNothing(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == c.Token, nil }
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.rt.ScriptSpawn(reportsWait, reportsWait)
	for n := 1; n <= 2; n++ {
		if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); !errors.Is(err, runtime.ErrReportsWait) {
			t.Fatalf("start %d answered %v, want the wait for the report", n, err)
		}
		h.wantState(StateQueued)
		h.wantBudgets(Budgets{})
	}
	if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err != nil || h.claim().Locator == nil {
		t.Fatalf("the start after the answer gave %v and the process %v", err, h.claim().Locator)
	}
}
