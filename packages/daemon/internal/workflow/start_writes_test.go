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

// The store's one write of a start (record.Store.StartTask), of the end of a join
// (record.Store.EndJoin) and of a step's pass (record.Store.PassStep, with record.DoneState) are the
// whole of what the engine writes on a task's row when it starts the task, ends its join and passes
// its step, so recordtest.PutPlan, which takes each task where a test says through those writes,
// leaves the rows the engine leaves, in a run that takes task attestations and in one that takes
// none. The plan holds a, b and c, with c needing both a and b. The engine starts a on the
// issue's branch and b on its own branch waiting for a join. c still waits for a and b.
// The helper puts the same plan in a store of its own, each task named only where the engine's row
// stands (b with its wait and what its start kept), and every column of every task's row is the
// same. Then b's join ends through the engine's fact, naming the head it left, and b's one step
// passes on its pull request; after each, the helper puts the plan again in a store of its own, b
// named with the heads the engine's row holds, and every column is the same again.
//
// This exercises the legacy engine's moves. The core adapter's completion is covered by
// TestTheCoreAndFixtureLeaveTheSameTaskAfterAnImplementationPass in workflowcore.
//
// The fault it catches is a write of a task's row the engine makes on a start, a join's end or a
// pass, in either mode, that the helper does not (its control: a column the engine's start writes
// beside StartTask, EndJoin leaving the start the wait kept, or the joined head written outside
// EndJoin, under which a row differs).
func TestTheRowsTheHelperPutsAreTheRowsTheEngineLeaves(t *testing.T) {
	t.Parallel()
	for _, attestations := range []bool{false, true} {
		t.Run(map[bool]string{false: "a run that takes no task attestations", true: "a run that takes task attestations"}[attestations], func(t *testing.T) {
			t.Parallel()
			engine := returnEngine()
			pool := modePool(t, attestations)
			root := stepRoot(t, pool, phase.Admitted)
			markRun(t, pool, root)
			seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
				planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting},
				planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
				if err != nil {
					return err
				}
				return engine.startReady(ctx, tx, issue, stored, "", "")
			})
			started := runPlanOf(t, pool, root)
			if started.TaskAttestations != attestations {
				t.Fatalf("the run takes task attestations: %t, want %t", started.TaskAttestations, attestations)
			}
			if b, _ := started.TaskOf("b"); b.StepWait != record.StepWaitJoin {
				t.Fatalf("after the engine's start, b stands as %+v, want its step waiting for its join", b)
			}
			helperPutsTheRowsOf(t, pool, root, started, attestations, true)

			b, _ := started.TaskOf("b")
			applyFactsRaw(t, pool, engine)("task-joined-b", intake.TaskJoined{Issue: root.Key, Generation: root.Generation, Task: "b",
				Branch: b.BranchOf(root.Key), Attempt: b.JoinAttempt, Head: "joined-head-b", Inputs: map[string]string{}, SourceHeads: map[string]string{}})
			joined := runPlanOf(t, pool, root)
			if b, _ := joined.TaskOf("b"); b.StepWait != record.StepWaitNone {
				t.Fatalf("after the end of b's join, b stands as %+v, want its step waiting for nothing", b)
			}
			helperPutsTheRowsOf(t, pool, root, joined, attestations, false)

			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 45, Branch: b.BranchOf(root.Key),
				HeadSHA: "head-b", Failing: []string{}})
			taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
			passed := runPlanOf(t, pool, root)
			if b, _ := passed.TaskOf("b"); b.State == record.TaskRunning || attestations != (b.PassedHead != "") {
				t.Fatalf("after b's pass, b stands as %+v, want it past its step with a passed head only where the run takes task attestations", b)
			}
			helperPutsTheRowsOf(t, pool, root, passed, attestations, false)
		})
	}
}

// modePool is a store whose runs take task attestations where attestations says so.
func modePool(t *testing.T, attestations bool) *pgxpool.Pool {
	t.Helper()
	if attestations {
		return attestationPool(t)
	}
	return migratedPool(t)
}

// markRun writes root's run as one its first phase starts, which takes pool's default for whether it
// takes task attestations (record.Store.MarkRunStarted).
func markRun(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, stepClock, true)
	})
}

// runPlanOf is the plan of root's run in pool.
func runPlanOf(t *testing.T, pool *pgxpool.Pool, root record.Issue) *record.StoredPlan {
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
// through recordtest.PutPlan, its run taking task attestations where attestations says, each task
// named only where engine's row stands, with the heads its row holds and, where waits says the steps
// that wait keep their waits, with each wait and what its start kept, and fails t where any column of
// a task's row differs from the engine's.
func helperPutsTheRowsOf(t *testing.T, enginePool *pgxpool.Pool, root record.Issue, engine *record.StoredPlan, attestations, waits bool) {
	t.Helper()
	pool := modePool(t, attestations)
	stepRoot(t, pool, phase.Admitted)
	markRun(t, pool, root)
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, row := range engine.Tasks {
		task := record.PlanTask{Issue: row.Issue, Generation: row.Generation, Task: row.Task, PlanVersion: row.PlanVersion, BlockText: row.BlockText,
			Needs: row.Needs, Merges: row.Merges, StepsByDefault: row.StepsByDefault, State: row.State, Place: row.Place,
			PassedHead: row.PassedHead, JoinedHead: row.JoinedHead, JoinedInputs: row.JoinedInputs}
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
