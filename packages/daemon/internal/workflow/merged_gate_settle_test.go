package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
