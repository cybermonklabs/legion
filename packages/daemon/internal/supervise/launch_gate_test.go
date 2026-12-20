package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A stop written after the outbox's start row was recorded on the claim (StartedBy) ends that
// start: the spawn the row then asks launches nothing, the claim stays queued with no process, and
// the spawn answers ErrStartStopped, so the row finishes without acting. The stop's fence is
// checked where the launch is made, not only where the row is accepted.
//
// The negative control is the launch gate taken out of launchTries (admitTry), under which the
// spawn after the stop starts a process.
func TestAStopAfterItsStartWasRecordedLeavesTheStartUnlaunched(t *testing.T) {
	t.Parallel()
	holds := true
	h, _ := refusingHarness(t, queuedClaim(), func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
	if err := h.m.StartedBy(h.ctx, 7, nil); err != nil {
		t.Fatalf("record start row 7: %v", err)
	}
	h.must(operatorStop)

	err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase})
	h.wantStarts(testToken, 0)
	if !errors.Is(err, ErrStartStopped) {
		t.Fatalf("the spawn of start row 7 after the stop answered %v, want ErrStartStopped", err)
	}
	if got, stored := h.claim(), h.store.load(testToken); got.State != StateQueued || got.Locator != nil || stored.State != StateQueued {
		t.Fatalf("after the stopped start's spawn the claim is %s with process %+v and stored %s, want it queued with none",
			got.State, got.Locator, stored.State)
	}
}

// A start's launch parked at its issue pod's gate, written launching with no process, is ended by
// an operator's stop while it waits: the grant that comes after starts nothing and the claim stays
// queued. This pins the stop the launch gate's read of the row holds to (admitTry: the row still
// launching at the try's generation); the stop's let-go drops the parked wake first (letGo), so
// the grant's decision finds nothing to run.
func TestAStopWhileAStartWaitsAtThePodsGateLeavesTheStartUnlaunched(t *testing.T) {
	t.Parallel()
	holds := true
	h := podHarness(t, "")
	stepStandsAnswering(&holds, nil)(&h.deps)
	first, second := h.endedPodRole(claim.RoleArchitect), h.endedPodRole(claim.RoleImplementer)
	h.mustPostTo(first.m, RequestSpawn{Claim: first.token, Exempt: true})
	h.wantStarts(first.token, 1)
	h.parks(second, RequestSpawn{Claim: second.token, Start: startOfPhase}, 0)

	if err := h.postPromptly(second, RequestStop{Claim: second.token, By: AskedByOperator, Asked: true}); err != nil {
		t.Fatalf("the operator's stop of the second, whose start waits at the pod's gate: %v", err)
	}
	h.loadEnds(first)
	h.settle(second.m)

	h.wantStarts(second.token, 0)
	if got := h.claimOf(second.m); got.State != StateQueued || got.Locator != nil {
		t.Fatalf("after the stop and the pod's grant the second is %s with process %+v, want it queued with none", got.State, got.Locator)
	}
}

// leavesAfterTheLaunchCheck is the store whose tree lifecycle check of a launch (CheckLaunch)
// answers as memStore's, and then has the claim's issue move to backlog, as a person's move that
// commits after that check and before the launch's try.
type leavesAfterTheLaunchCheck struct {
	*memStore
	leave bool
}

func (s *leavesAfterTheLaunchCheck) CheckLaunch(ctx context.Context, c Claim) error {
	err := s.memStore.CheckLaunch(ctx, c)
	if s.leave {
		s.setIssueStatus(c.Issue, "backlog")
	}
	return err
}

// An issue whose status leaves the workflow after its claim's launch passed the tree lifecycle
// check (CheckLaunch) and before the launch's try starts a process launches nothing: the gate
// right before the start reads the issue's status from the store (admitTry), and a claim that
// holds no task of work its issue still holds ends with no process started, queued. The control
// row is the same launch over an issue that stays in the workflow, which starts once.
//
// The negative control is the gate's read of the issue's status taken out, under which the launch
// over the issue moved to backlog starts a process.
func TestAnIssueThatLeftTheWorkflowAfterTheLaunchCheckLaunchesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		leave  bool
		starts int
	}{
		{"the issue moves to backlog after the launch check", true, 0},
		{"the control: the issue stays in the workflow", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			holds := true
			h := newBareHarness(t)
			stepStandsAnswering(&holds, nil)(&h.deps)
			h.store.setIssueStatus(queuedClaim().Issue, "in_progress")
			h.deps.Store = &leavesAfterTheLaunchCheck{memStore: h.store, leave: tc.leave}
			if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
				t.Fatal(err)
			}
			h.start(queuedClaim())

			_ = h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase})
			h.wantStarts(testToken, tc.starts)
			if got := h.claim(); tc.leave && (got.State != StateQueued || got.Locator != nil) {
				t.Fatalf("after the launch over the issue that left the workflow the claim is %s with process %+v, want it queued with none",
					got.State, got.Locator)
			}
		})
	}
}

// A person's retry of a claim an operator stopped launches it (dispatch://INFRA-956 R3): the
// stop's end raised the fence to the claim's newest start row (Claim.StoppedStartRow), and the
// fence holds only a launch a workflow start raised (Claim.Start), which a person's retry is not.
//
// The negative control is the gate fencing every launch on the claim's newest start row, a
// person's retry among them, under which the retry starts nothing.
func TestAPersonsRetryOfAClaimAnOperatorStoppedLaunchesIt(t *testing.T) {
	t.Parallel()
	h, _ := refusingHarness(t, queuedClaim())
	h.reach(StateReady)
	if err := h.m.StartedBy(h.ctx, 7, nil); err != nil {
		t.Fatalf("record start row 7: %v", err)
	}
	h.must(operatorStop)
	if stored := h.store.load(testToken); stored.State != StateQueued || stored.StoppedStartRow != 7 {
		t.Fatalf("after the stop the store holds %s with the stop's fence at %d, want queued at 7", stored.State, stored.StoppedStartRow)
	}
	started := h.starts(testToken)

	h.must(RequestAskedRetry{Claim: testToken, By: AskedByOperator})
	if n := h.starts(testToken) - started; n != 1 {
		t.Fatalf("the operator's retry of the stopped claim started %d processes, want one", n)
	}
	if got := h.claim(); got.State != StateLaunching || got.Locator == nil {
		t.Fatalf("after the retry the claim is %s with process %+v, want it launching with the process it started", got.State, got.Locator)
	}
}
