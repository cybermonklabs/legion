package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAReviewTypeAttestersFailOfAnInputReturnsTheInput(t *testing.T) {
	const merge = "8037bc518ba01c556f25cf93d75b203105bcd6b2"
	t.Parallel()
	for _, tc := range []struct {
		name, base, merge string
		merged, delivered bool
	}{
		{name: "open"},
		{name: "merged into release", base: "release", merge: merge, merged: true},
		{name: "merge commit not recorded", base: "main", merged: true},
		{name: "delivered to main", base: "main", merge: merge, merged: true, delivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reviewTypeFailOfAnInput(t, tc.base, tc.merge, tc.merged, tc.delivered)
		})
	}
}

func reviewTypeFailOfAnInput(t *testing.T, base, merge string, merged, delivered bool) {
	t.Helper()
	const head = "dc8b60fbf444502e18f12cc6f744c25d8b6e12ff"
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1), doesNotMerge: true},
		planTask{id: "c", steps: []string{"critic"}, agents: []claim.Agent{"critic-c"}, needs: []string{"a"}, state: record.TaskWaiting})
	pr := f.pulls["a"]
	pr.Task, pr.Generation, pr.HeadSHA = "a", int64(f.issue.Generation), head
	if merged {
		pr.State, pr.Base, pr.MergeSHA, pr.MergedAt = record.PullRequestMerged, base, merge, stepClock
	}
	seedPR(t, f.pool, pr)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		bound, err := tx.Exec(ctx, `update step_starts set pr_repo = $2, pr_number = $3
			where issue = $1 and generation = $4 and task = 'a' and kind = 'step' and place = 1`,
			f.issue.Key, pr.Repo, pr.Number, pr.Generation)
		if err != nil {
			return err
		}
		if bound.RowsAffected() != 1 {
			t.Fatalf("bound %d implementation runs to #%d, want exactly one", bound.RowsAffected(), pr.Number)
		}
		if err := records.SetPassedHead(ctx, tx, f.issue.Key, f.issue.Generation, "a", head); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, f.issue.Key, f.issue.Generation, "a", head, nil); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_steps set type = 'review' where issue = $1 and task = 'c'`, f.issue.Key); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, f.issue.Key, 1, "c"), stepPlace(1), record.TaskRunning)
	})
	f.useMergedFailureHead()
	standAsRows(t, f.pool, f.issue.Key)
	onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, scope TaskScope) error {
		got, err := f.engine.scopePullRequestRow(ctx, tx, scope)
		if err == nil && (got == nil || got.Number != pr.Number || got.Task != "a" || got.HeadSHA != head) {
			t.Fatalf("A's completed run points to %+v, want its own #%d at %s", got, pr.Number, head)
		}
		return err
	})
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
