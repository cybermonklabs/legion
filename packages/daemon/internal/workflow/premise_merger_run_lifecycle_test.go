package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// openMergeRuns is how many open merge runs step_starts holds for issue.
func openMergeRuns(t *testing.T, pool *pgxpool.Pool, issue string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and kind = 'merge' and run = 'open'`, issue).Scan(&n); err != nil {
		t.Fatalf("count the open merge runs of %s: %v", issue, err)
	}
	return n
}

// An open merger run stays at a place its task stands at, running or held for a cause other than its
// children (E3): a merger's claim failing at the merge holds its task there, held, with the run
// still open; and the moves that take a task off its merge end its run. A merger's completion then
// finds no open merger run at a place its task does not stand at. The child LEGION-209 is moved into
// merging, its merger run open; its claim fails, which holds the task and leaves the run open; and a
// stop of the task ends that run (the engine's endStoppedRun).
func TestPremiseAnOpenMergerRunStandsAtItsHeldOrRunningTask(t *testing.T) {
	t.Parallel()
	t.Run("a failed merger's claim holds the task with its run open", func(t *testing.T) {
		pool := migratedPool(t)
		engine := stepEngine(nil)
		seedAt(t, pool, stepRoot(t, pool, phase.Reviewing), phase.Reviewing)
		mergingChild(t, pool, engine)
		if n := openMergeRuns(t, pool, "LEGION-209"); n != 1 {
			t.Fatalf("the move into merging left %d open merge runs, want 1: this case proves nothing", n)
		}
		if result := applyFacts(t, pool, engine)("merger-failed", failedClaim("LEGION-209", claim.RoleMerger)); result.Refusal != nil {
			t.Fatalf("the merger's claim failure was refused: %+v", result.Refusal)
		}
		issue := issueOf(t, pool, engine, "LEGION-209")
		if issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Merging || issue.Hold.Reason == record.HoldForChildren {
			t.Fatalf("%s stands in %s with hold %+v, want held from merging for a cause other than its children", "LEGION-209", issue.Phase, issue.Hold)
		}
		if task := taskOf(t, pool, engine, "LEGION-209"); task.State != record.TaskHeld || task.Place.Kind != record.PlaceMerge {
			t.Fatalf("the merging task is %s at %+v, want held at its merge", task.State, task.Place)
		}
		if n := openMergeRuns(t, pool, "LEGION-209"); n != 1 {
			t.Fatalf("the claim failure left %d open merge runs, want 1: a hold ends no run", n)
		}
	})
	t.Run("a stop of the merging task ends its run", func(t *testing.T) {
		pool := migratedPool(t)
		engine := stepEngine(nil)
		seedAt(t, pool, stepRoot(t, pool, phase.Reviewing), phase.Reviewing)
		mergingChild(t, pool, engine)
		if n := openMergeRuns(t, pool, "LEGION-209"); n != 1 {
			t.Fatalf("the move into merging left %d open merge runs, want 1: this case proves nothing", n)
		}
		stop := intake.TaskStopped{Issue: "LEGION-209", Task: "default", By: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect)), Generation: 3}
		if result := applyFacts(t, pool, engine)("stop", stop); result.Refusal != nil {
			t.Fatalf("the stop of the merging task was refused: %+v", result.Refusal)
		}
		if n := openMergeRuns(t, pool, "LEGION-209"); n != 0 {
			t.Fatalf("the stop left %d open merge runs, want 0: a stop ends the stopped task's run", n)
		}
	})
}

// The gate's opening writes the generation's first plan and marks the run started before it starts
// any step (W5, W6): the gate's opening settles the plan (planFirstStep) and, on the move out of
// admitted, marks the run started (markRunStarted) ahead of each ready task's start (startReady), so
// the only open runs of the generation after the gate are the first steps the gate itself started.
// A root at admitted whose generation holds no run is opened; afterward its plan rows and its
// run-started row stand, and its one open run is its first step.
func TestPremiseTheGateWritesThePlanAndRunStartBeforeAnyRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	if n := runsOfGeneration(t, pool, root.Key, root.Generation); n != 0 {
		t.Fatalf("the generation holds %d runs before the gate, want 0: this case proves nothing", n)
	}
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	if n := planTaskRows(t, pool, root.Key, root.Generation); n == 0 {
		t.Fatalf("the gate wrote no plan task rows for %s, want its plan settled", root.Key)
	}
	if !runStartedRow(t, pool, root.Key, root.Generation) {
		t.Fatalf("the gate wrote no run-started row for %s, want the run marked started", root.Key)
	}
	open := openStepRuns(t, pool, root.Key, root.Generation)
	if len(open) != 1 || open[0] != 1 {
		t.Fatalf("after the gate the generation's open step runs are at places %v, want only the first step: the gate started no run before its plan and run-started writes", open)
	}
}

func runsOfGeneration(t *testing.T, pool *pgxpool.Pool, issue string, generation uint64) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and generation = $2`, issue, int64(generation)).Scan(&n); err != nil {
		t.Fatalf("count the runs of %s at generation %d: %v", issue, generation, err)
	}
	return n
}

func planTaskRows(t *testing.T, pool *pgxpool.Pool, issue string, generation uint64) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from plan_tasks where issue = $1 and generation = $2`, issue, int64(generation)).Scan(&n); err != nil {
		t.Fatalf("count the plan tasks of %s at generation %d: %v", issue, generation, err)
	}
	return n
}

func runStartedRow(t *testing.T, pool *pgxpool.Pool, issue string, generation uint64) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(t.Context(), `select exists (select 1 from run_retros where issue = $1 and generation = $2 and started_at is not null)`,
		issue, int64(generation)).Scan(&ok); err != nil {
		t.Fatalf("read the run-started row of %s at generation %d: %v", issue, generation, err)
	}
	return ok
}

func openStepRuns(t *testing.T, pool *pgxpool.Pool, issue string, generation uint64) []int {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select place from step_starts where issue = $1 and generation = $2 and kind = 'step' and run = 'open' order by place`,
		issue, int64(generation))
	if err != nil {
		t.Fatalf("read the open step runs of %s at generation %d: %v", issue, generation, err)
	}
	var places []int
	for rows.Next() {
		var place int
		if err := rows.Scan(&place); err != nil {
			t.Fatal(err)
		}
		places = append(places, place)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return places
}
