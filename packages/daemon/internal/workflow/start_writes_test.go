package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// The store's one write of a start (record.Store.StartTask) and of the end of a join
// (record.Store.EndJoin) are the whole of what the engine writes on a task's row when it starts the
// task and ends its join, so recordtest.PutPlan, which takes each task where a test says through
// those writes, leaves the rows the engine leaves. The plan holds a, b and c, c needing a. The engine
// starts the ready tasks: a on the issue's branch, b on a branch of its own with its step waiting for
// its join, and c waiting for a. The helper puts the same plan in a store of its own, each task named
// only where the engine's row stands (b with its wait and what its start kept), and every column of
// every task's row is the same. Then b's join ends, through the engine's fact and through the
// helper's default end of a join in a third store, and every column is the same again.
//
// The fault it catches is a write of a task's row the engine makes on a start or the end of a join
// and the helper does not (its control: a column the engine's start writes beside StartTask, or
// EndJoin leaving the start the wait kept, under which a row differs).
func TestTheRowsTheHelperPutsAreTheRowsTheEngineLeaves(t *testing.T) {
	t.Parallel()
	engine := returnEngine()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskWaiting})
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return engine.startReady(ctx, tx, issue, stored, "", "")
	})
	started := storedPlanOf(t, pool, root)
	if b, _ := started.TaskOf("b"); b.StepWait != record.StepWaitJoin {
		t.Fatalf("after the engine's start, b stands as %+v, want its step waiting for its join", b)
	}
	helperPutsTheRowsOf(t, pool, root, started, true)

	b, _ := started.TaskOf("b")
	applyFactsRaw(t, pool, engine)("task-joined-b", intake.TaskJoined{Issue: root.Key, Generation: root.Generation, Task: "b",
		Branch: b.BranchOf(root.Key), Attempt: b.JoinAttempt})
	joined := storedPlanOf(t, pool, root)
	if b, _ := joined.TaskOf("b"); b.StepWait != record.StepWaitNone {
		t.Fatalf("after the end of b's join, b stands as %+v, want its step waiting for nothing", b)
	}
	helperPutsTheRowsOf(t, pool, root, joined, false)
}

// storedPlanOf is the plan of root's run in pool.
func storedPlanOf(t *testing.T, pool *pgxpool.Pool, root record.Issue) *record.StoredPlan {
	t.Helper()
	var stored *record.StoredPlan
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		stored, err = record.NewStore().Plan(t.Context(), tx, root.Key, root.Generation)
		return err
	})
	return stored
}

// helperPutsTheRowsOf puts engine's plan, as the engine left it in enginePool, in a store of its own
// through recordtest.PutPlan, each task named only where engine's row stands and, where waits says
// the steps that wait keep their waits, with each wait and what its start kept, and fails t where
// any column of a task's row differs from the engine's.
func helperPutsTheRowsOf(t *testing.T, enginePool *pgxpool.Pool, root record.Issue, engine *record.StoredPlan, waits bool) {
	t.Helper()
	pool := migratedPool(t)
	stepRoot(t, pool, phase.Implementing)
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, row := range engine.Tasks {
		task := record.PlanTask{Issue: row.Issue, Generation: row.Generation, Task: row.Task, PlanVersion: row.PlanVersion, BlockText: row.BlockText,
			Needs: row.Needs, Merges: row.Merges, StepsByDefault: row.StepsByDefault, State: row.State, Place: row.Place}
		if waits && row.StepWait != record.StepWaitNone {
			task.StepWait, task.StepWaitSince, task.WaitedStart = row.StepWait, row.StepWaitSince, row.WaitedStart
		}
		tasks = append(tasks, task)
		steps = append(steps, engine.Steps[row.Task]...)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return recordtest.PutPlan(t.Context(), tx, record.NewStore(), engine.Version, tasks, steps)
	})
	want, got := taskColumns(t, enginePool, root), taskColumns(t, pool, root)
	if len(got) != len(want) {
		t.Fatalf("the helper put %d task rows, and the engine holds %d", len(got), len(want))
	}
	for task, row := range want {
		if got[task] != row {
			t.Fatalf("task %s's row the helper puts reads\n%s\nand the engine's reads\n%s", task, got[task], row)
		}
	}
}

// taskColumns is every column of each task's row of root's run in pool, by task, as JSON.
func taskColumns(t *testing.T, pool *pgxpool.Pool, root record.Issue) map[string]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select task, to_jsonb(p)::text from plan_tasks p where issue = $1 and generation = $2`,
		root.Key, int64(root.Generation))
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var r [2]string
		return r, row.Scan(&r[0], &r[1])
	})
	if err != nil {
		t.Fatal(err)
	}
	byTask := map[string]string{}
	for _, r := range columns {
		byTask[r[0]] = r[1]
	}
	return byTask
}
