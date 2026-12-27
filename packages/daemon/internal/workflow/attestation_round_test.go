package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAReviewTypeAttestersFailOfAnInputReturnsTheInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, base, merge string
		merged, delivered bool
	}{
		{name: "open"},
		{name: "merged into release", base: "release", merge: "merge-a", merged: true},
		{name: "merge commit not recorded", base: "main", merged: true},
		{name: "delivered to main", base: "main", merge: "merge-a", merged: true, delivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reviewTypeFailOfAnInput(t, tc.base, tc.merge, tc.merged, tc.delivered)
		})
	}
}

func reviewTypeFailOfAnInput(t *testing.T, base, merge string, merged, delivered bool) {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1), doesNotMerge: true},
		planTask{id: "c", steps: []string{"critic"}, agents: []claim.Agent{"critic-c"}, needs: []string{"a"}, state: record.TaskWaiting})
	if merged {
		pr := f.pulls["a"]
		pr.Task, pr.State, pr.Base, pr.MergeSHA = "a", record.PullRequestMerged, base, merge
		seedPR(t, f.pool, pr)
	}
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
	if delivered {
		if got := tasks["a"]; got.State != record.TaskPassed || got.Counts.Pass != 0 {
			t.Fatalf("a after the critic's fail is %s with counts %+v; its protected delivery must not be returned", got.State, got.Counts)
		}
		return
	}
	if tasks["a"].State != record.TaskRunning || tasks["a"].Counts.Pass != 1 {
		t.Fatalf("a after the critic's fail is %s with counts %+v, want it running again with one pass", tasks["a"].State, tasks["a"].Counts)
	}
}
