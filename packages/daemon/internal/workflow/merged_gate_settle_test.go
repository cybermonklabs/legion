package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// D merges (implementer, then the owner's acceptance) and needs A, which is done, and X, which runs
// again after it passed (TestTheGateOfATaskThatMergesMergedStaysShutWhileAnotherTaskRuns's
// fixture, so D is the plan's one task that merges). D's own pull request merged at head-d. The
// owner's sign-off, as the route sends it (rootsSignOff), brings D to its merge's gate, where it
// waits for attestation while X runs. Then X passes at head-x and is done, and the issue settles.
// A task whose own pull request merged stands as merged at its gate, and the gate opens once every
// other task is done: after the settle D is past its gate, and no read of head-d is queued, since no
// read can send merged work back (main's #9982: mergeAttested asks the read only where the task's
// own pull request has not merged, workflow/attestation.go:863-871 at 689380f4).
//
// The fault it catches is the workflow core's gate asking the read of a merged task's head
// (core/workflow/attest.go's mergeAttested): the read's carrier runs the apply's queued starts
// first, which writes D's move into its merge before take_merge claims it, so take_merge fails
// ("the step moved the task into its merge place in no move Save left") and the settle fails with
// it, every time, leaving D at its gate. Its control is mergeAttested asking the read only where
// !onMainByOwnPullRequest(t), under which D goes on to its merge.
//
// A gate wait seeded on D's row with no sign-off recorded is no case here: the core moves a task
// out of an attestation wait only where its step's row completed, and the owner's acceptance has
// no phases row but its recorded sign-off (corerun/workflowcore's signOffRows), which every
// sign-off writes (record.Store.MarkSignedOff), on main as here.
func TestAMergedTaskAtItsGateGoesOnOnceTheOtherTasksAreDone(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a", "x"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d")
	})
	pr := f.pulls["d"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	signOff := rootsSignOff(t, f.pool, f.engine, f.issue.Key)
	signOff.Task = "d"
	mustTake(t, "the owner's sign-off of D", applyFactsRaw(t, f.pool, f.engine)("sign-off-d", signOff))
	if d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]; d.State != record.TaskRunning || d.Place != stepPlace(2) || d.StepWait != record.StepWaitAttestation {
		t.Fatalf("D while X runs = %+v, want it waiting for attestation at its merge's gate: the case's premise", d)
	}
	// X passes at head-x and is done, as its own finish makes it: its passed head and its done standing.
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "x", "head-x"); err != nil {
			return err
		}
		stored, err := f.engine.store.Plan(t.Context(), tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		x, _ := stored.TaskOf("x")
		return f.engine.store.MoveTask(t.Context(), tx, x.ID, stepPlace(1), record.TaskDone)
	})
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State == record.TaskRunning && d.Place == stepPlace(2) && d.StepWait == record.StepWaitAttestation {
		t.Fatalf("D, merged, after X is done and a settle = %+v, want it past its merge's gate", d)
	}
	if _, queued := f.queuedRead("d"); queued {
		t.Fatalf("a read of D's head was queued, though its own pull request merged (D: %+v)", d)
	}
}
