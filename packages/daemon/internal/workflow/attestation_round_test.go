package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A failed input that an attester of the type review returns goes back to its implementation: c,
// which needs a and implements nothing, runs the deployment's critic, a role of the type review,
// and the critic's fail of a returns a to its implementation step, running, with one pass.
//
// Until Main's decision of 2026-12-16 (INFRA-3570) this test also wanted one review round counted
// on a, which the workflow core's countRound wrote through Save. The core counts no round now, and
// on this path the engine's own cap (Engine.recordRound) is not reached, so a's record keeps
// Rounds 0: the test asserts the return alone.
func TestAReviewTypeAttestersFailOfAnInputReturnsTheInput(t *testing.T) {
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
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, f.issue.Key, 1, "c"), stepPlace(1), record.TaskRunning)
	})
	standAsRows(t, f.pool, f.issue.Key)
	onTask(t, f.pool, f.engine, f.issue.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.start(ctx, tx, s, "critic", record.WaitedStart{}, taskPull{})
	})
	deliverStart(t, f.pool, f.issue.Key, "c", "critic")
	mustTake(t, "the critic failing a", f.complete("c", "critic", "critic-c", "fail", "critic-failed-a", "a"))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if tasks["a"].State != record.TaskRunning || tasks["a"].Counts.Pass != 1 {
		t.Fatalf("a after the critic's fail is %s with counts %+v, want it running again with one pass", tasks["a"].State, tasks["a"].Counts)
	}
}
