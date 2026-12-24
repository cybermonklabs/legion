package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestA1BacklogReturnKeepsEachRunningCursorInTheNewEpoch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmissionWithGate(t, 2, config.DesignGateOff, nil)
	const root = "LEGION-714"
	ctx := t.Context()
	projection := func(status string, epoch, revision int64) {
		t.Helper()
		inTx(t, pool, func(tx pgx.Tx) {
			if _, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: root, Project: testProject,
				Status: status, RunEpoch: epoch, Revision: revision, Mode: "a1", ModeEpoch: 1,
				Legion: true, AppliedEventSeq: revision}); err != nil {
				t.Fatal(err)
			}
		})
	}
	projection("in_progress", 1, 1)
	putThreeTasks(t, pool, root)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := seedPut(context.Background(), tx, record.NewStore(), record.Issue{
			Key: root, Tree: root, Project: testProject, Title: root, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A",
			HandedOver: true, LastDispatchSeq: 1, Generation: 1, Phase: phase.Implementing,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		}); err != nil {
			t.Fatal(err)
		}
	})
	takeSlot(t, pool, root)
	seedLifecycle(t, pool, root)
	move := func(status string, seq int64) {
		t.Helper()
		apply(t, pool, admission, "epoch-"+status, intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets",
			Seq: seq, Type: "issue.updated", Status: status, Title: root, Rank: "A", HandedOver: true}, admission.engine)
	}
	move("backlog", 2)
	todo := intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: root, Rank: "A", HandedOver: true}
	if _, err := applyRankedFact(t, ctx, pool, "dispatch", "epoch-todo", todo, admission.engine, admission); err == nil {
		t.Fatal("the early todo committed before the stopped epoch had arrived")
	}
	if got := issue(t, pool, root); got.Generation != 1 || got.Status != "backlog" {
		t.Fatalf("the early todo changed the parked run: %+v", got)
	}
	projection("", 2, 2)
	if _, err := applyRankedFact(t, ctx, pool, "dispatch", "epoch-todo", todo, admission.engine, admission); err == nil {
		t.Fatal("the todo committed with a stopped epoch but no typed status")
	}
	projection("todo", 2, 3)
	todo.RunEpoch = 3
	if _, err := applyRankedFact(t, ctx, pool, "dispatch", "epoch-todo", todo, admission.engine, admission); err == nil {
		t.Fatal("the todo committed with the preceding run's active projection")
	}
	if got := issue(t, pool, root); got.Generation != 1 {
		t.Fatalf("the lagging projection opened a new generation: %+v", got)
	}
	projection("todo", 3, 4)
	if _, err := applyRankedFact(t, ctx, pool, "dispatch", "epoch-todo", todo, admission.engine, admission); err != nil {
		t.Fatalf("readmit the same observation after its engine projection: %v", err)
	}
	got := issue(t, pool, root)
	if got.Generation != 2 || !got.HandedOver {
		t.Fatalf("return did not open a new daemon run: %+v", got)
	}
	const q = `select state, position, run_epoch from plan_tasks where issue=$1 and generation=2 and task=$2`
	for _, want := range []struct {
		task, state string
		position    int
	}{{"a", "running", 1}, {"b", "running", 2}, {"c", "stopped", 3}, {"z", "waiting", 0}} {
		var state string
		var position int
		var epoch int64
		if err := pool.QueryRow(ctx, q, root, want.task).Scan(&state, &position, &epoch); err != nil ||
			state != want.state || position != want.position || epoch != 3 {
			t.Errorf("returned task %s: %s at step %d epoch %d, error %v; want %s at %d in epoch 3", want.task, state, position, epoch, err, want.state, want.position)
		}
	}
	spPass(t, pool, admission)
	finish := func(id int64) bool {
		row, claimed := keptClaim(t, pool, id)
		if !claimed {
			return false
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
		}); err != nil {
			t.Fatal(err)
		}
		return true
	}
	predecessors, err := pool.Query(ctx, `select id from outbox
		where issue = $1 and kind in ('issue_release', 'issue_branch') order by id`, root)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(predecessors, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if !finish(id) {
			t.Fatalf("the lane could not finish preceding teardown or branch row %d", id)
		}
	}
	rows, err := pool.Query(ctx, `select id, payload->>'planTask' from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload ? 'planTask'
		and coalesce(payload->>'task', '') <> '' order by id`, root)
	if err != nil {
		t.Fatal(err)
	}
	type owedStart struct {
		id   int64
		task string
	}
	starts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedStart, error) {
		var start owedStart
		err := row.Scan(&start.id, &start.task)
		return start, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(starts) != 2 || starts[0].task == starts[1].task {
		t.Fatalf("the return queued %v; want one start for each open task a and b", starts)
	}
	for _, start := range starts {
		if start.task != "a" && start.task != "b" {
			t.Fatalf("the return queued start for stopped or unstarted task %q", start.task)
		}
		if !finish(start.id) {
			t.Fatalf("the lane could not claim the new run's start for task %s", start.task)
		}
	}
}
