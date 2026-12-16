package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A failed input that an attester of the type review returns counts a review round on that input,
// as a review's request for changes does: c, which needs a and implements nothing, runs the
// deployment's critic, a role of the type review, and the critic's fail of a returns a to its
// implementation with one pass and one round counted, so its fails reach review_round_cap. The
// fault: the return counted a round only for a review's request for changes, and the fail of a
// role of the type review, TriggerStepFailed, counted none (its control: returnAttested counting a
// round for TriggerReviewRejected alone, under which a counts no round).
func TestAReviewTypeAttestersFailOfAnInputCountsItsRound(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"critic"}, agents: []claim.Agent{"critic-c"}, needs: []string{"a"}, state: record.TaskWaiting})
	f.engine = withDeployment(f.engine)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if _, err := tx.Exec(ctx, `update plan_steps set type = 'review' where issue = $1 and task = 'c'`, f.issue.Key); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		inputs, _ := stored.JoinInputs("c")
		return recordtest.PutTasks(ctx, tx, records, stepClock, []record.PlanTask{{Issue: f.issue.Key, Generation: 1, Task: "c",
			State: record.TaskRunning, Place: stepPlace(1), JoinedHead: "head-c", JoinedInputs: inputs}})
	})
	seedTaskPR(t, f.pool, f.issue.Key, "c", 45)
	standAsRows(t, f.pool, f.issue.Key)
	onTask(t, f.pool, f.engine, f.issue.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.start(ctx, tx, s, "critic", record.WaitedStart{}, taskPull{})
	})
	deliverStart(t, f.pool, f.issue.Key, "c", "critic")
	mustTake(t, "the critic failing a", f.complete("c", "critic", "critic-c", "fail", "critic-failed-a", "a"))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if tasks["a"].State != record.TaskRunning || tasks["a"].Counts.Pass != 1 || tasks["a"].Counts.Rounds != 1 {
		t.Fatalf("a after the critic's fail is %s with counts %+v, want it running again with one pass and one round", tasks["a"].State, tasks["a"].Counts)
	}
}
