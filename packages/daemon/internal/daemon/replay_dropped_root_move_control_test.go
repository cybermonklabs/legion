package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Runtime control for INFRA-9179 (scratch, not for merge): the operator replay that daemon_api.go
// builds (intake.NewGiveUps over the consumers' records, Held wired to admission, the workflow's
// handlers) replays a given-up backlog of a running root. The engine gate
// (workflow/engine_dispatch.go:40-43) drops a root move without its history read, so this control
// reports whether the replay answers applied while the record is unchanged.
func TestControlOperatorReplayOfADroppedRootMove(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	before := viewOf(t, rig.w.pool, reconcileRunning)
	given := rig.giveUp(t, rig.client.move(t, reconcileRunning, "status", backlog), 11)

	answer, err := rig.replayAnswer(t, given, true)
	if err != nil {
		t.Fatalf("replay give-up %d: %v", given.ID, err)
	}
	after := viewOf(t, rig.w.pool, reconcileRunning)
	t.Logf("CONTROL before=%+v replay answer=%+v after=%+v", before, answer, after)
	if len(answer.Replayed) != 1 {
		t.Fatalf("CONTROL UNKNOWN: the replay answered %+v, want one record", answer)
	}
	moved := after.DispatchStatus == "backlog" && after.Phase != phase.Implementing
	if answer.Replayed[0].Outcome == intake.ReplayApplied && answer.Remaining == 0 && !moved {
		t.Errorf("FAULT: the replay answered %q with nothing left, and %s is unchanged: %+v", answer.Replayed[0].Outcome, reconcileRunning, after)
	}

	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	rig.settleTaskAdmission(t)
	native := viewOf(t, rig.w.pool, reconcileRunning)
	t.Logf("CONTROL after the native give-up reconcile=%+v", native)
	if native.DispatchStatus != "backlog" || native.Slot {
		t.Errorf("the native give-up reconcile left %s at %+v, want Dispatch's backlog taken and no slot", reconcileRunning, native)
	}
}
