package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// replayNative replays given as the daemon's API does under native custody: the give-ups read the
// consumers' records, whose spec hands each project issue to the issue worker and wakes the issue's
// reconcile on a give-up (workflow_lifecycle.go, daemon_api.go).
func (r *issueReconcileRig) replayNative(t *testing.T, given record.IntakeFailure) intake.ReplayAnswer {
	t.Helper()
	spec := intake.ConsumerSpec{Project: "CAPTURE", Logger: r.w.log, ReadDispatchEvent: r.client.IssueEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the native replay of the issue reconcile's tests"),
		PrepareRepository:        r.w.prepareRepository, DispatchGivenUp: r.w.wakeIssueReconcile}
	r.w.taskIssues.configureIntake(&spec)
	giveUps, err := intake.NewGiveUps(intake.Records{Pool: r.w.pool, Spec: spec, Held: r.w.admission.HoldsIssue}, r.w.handlers...)
	if err != nil {
		t.Fatalf("NewGiveUps: %v", err)
	}
	answer, err := giveUps.Replay(t.Context(), record.IntakeSelector{ID: given.ID}, "operator")
	if err != nil {
		t.Fatalf("replay give-up %d: %v", given.ID, err)
	}
	return answer
}

// TestAReplayUnderNativeCustodyIsReconciledFromTheRowsCurrentFacts: under native custody the replay
// of a project issue's given-up event applies none of the event. It closes the give-up as reconciled
// and wakes the issue's reconcile, whose read of Dispatch's row gives a level root the links the
// given-up event carried (R53, spec INFRA-3570 v193 line 429: the daemon recovers from current facts,
// without replay).
func TestAReplayUnderNativeCustodyIsReconciledFromTheRowsCurrentFacts(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	given := rig.giveUp(t, rig.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/8"), 11)

	answer := rig.replayNative(t, given)
	if len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayReconciled || answer.Remaining != 0 {
		t.Fatalf("the replay of give-up %d answered %+v, want the one record reconciled and none left", given.ID, answer)
	}
	if got := linksOf(t, rig, reconcileRunning); len(got) != 0 {
		t.Fatalf("the replay itself gave %s links %+v; it applies none of the event, so only the read it wakes may", reconcileRunning, got)
	}
	if !rig.w.owesIssueReconcile() {
		t.Fatalf("the replay of give-up %d woke no reconcile of %s", given.ID, reconcileRunning)
	}

	rig.w.reconcileOwed(t.Context())
	rig.settleTaskAdmission(t)
	linked(t, rig, reconcileRunning, "the reconcile the replay woke", linkedPull{Repo: "acme/widgets", Number: 8})
}
