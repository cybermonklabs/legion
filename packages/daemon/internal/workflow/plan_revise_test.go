package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A running task that a later version gives a new need waits for that need at its next step: of
// a (`implementer:a tester:at`) and b (`implementer:b tester:bt`), both running, and z needing them,
// version 2 makes a need b. a's implementation passes, and a's tester does not start while b runs,
// though a stands at its tester's step, and no join of a's needs is queued; once b is done, that
// join is queued, and a's tester starts once it ends (joinEnds).
//
// The fault it catches is a new need that holds back no later work of a running task (its control:
// the version taken with no mark of the need, under which a's tester starts while b runs).
func TestANewNeedOfARunningTaskHoldsItsNextStepUntilTheNeedIsDone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a", "tester:at"}, agents: []claim.Agent{"impl-a", "test-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b", "tester:bt"}, agents: []claim.Agent{"impl-b", "test-b"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"tester:z"}, agents: []claim.Agent{"test-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "a", "b")
	mustTake(t, "version 2, a needs b", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"implementer:a", "tester:at"}, "b"),
		keyed(t, "b", "", []string{"implementer:b", "tester:bt"}),
		keyed(t, "z", "", []string{"tester:z"}, "a"))))

	// The moves end no join (taskMovesRaw): a's join is queued only once b is done, and it ends below.
	taskMovesRaw(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))
	if starts := startsOfTask(t, pool, root.Key, claim.RoleTester, "a"); len(starts) != 0 {
		t.Fatalf("a's tester started while its new need b runs: %+v", starts)
	}
	if joins := joinRowsOf(t, pool, root.Key); len(joins) != 0 {
		t.Fatalf("the joins queued while a's new need b runs = %v, want none", joins)
	}

	taskMovesRaw(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	taskMovesRaw(t, pool, engine, root.Key, "b", TriggerTesterPassed, "")
	assertTask(t, tasksOf(t, pool, engine, root.Key), "b", record.TaskDone, stepPlace(2))
	if a := tasksOf(t, pool, engine, root.Key)["a"]; a.StepWait != record.StepWaitJoin {
		t.Fatalf("a once b is done waits for %q, want the join of its needs", a.StepWait)
	}
	if starts := startsOfTask(t, pool, root.Key, claim.RoleTester, "a"); len(starts) != 0 {
		t.Fatalf("a's tester started before the join of its needs ended: %+v", starts)
	}

	joinEnds(t, pool, engine, root.Key, "a")
	if starts := startsOfTask(t, pool, root.Key, claim.RoleTester, "a"); len(starts) != 1 {
		var dump []string
		for _, q := range []string{
			`select kind || ' ' || payload::text from outbox where issue = $1 order by id`,
			`select task || ' ' || kind || ' ' || place || ' ' || starts || ' ' || run || ' ' || role from step_starts where issue = $1 order by task, place, starts`,
			`select task || ' ' || state || ' ' || position || ' wait=' || step_wait || ' joins=' || joins_needs::text from plan_tasks where issue = $1 order by task`,
		} {
			rows, err := pool.Query(t.Context(), q, root.Key)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			dump = append(dump, got...)
		}
		t.Fatalf("a's tester starts once b is done and a's join ended = %+v, want one; state:\n%s", starts, strings.Join(dump, "\n"))
	}
	if a := tasksOf(t, pool, engine, root.Key)["a"]; a.State != record.TaskRunning || a.Place != stepPlace(2) || a.JoinsNeeds {
		t.Fatalf("a after its join = %s at %+v, joins needs %v; want running at its tester's step 2, the mark cleared", a.State, a.Place, a.JoinsNeeds)
	}
}

// A version that adds a step after a task whose work merges, one at its retro, is refused, naming
// the task: that work stands as it is.
func TestAVersionThatAddsAStepAfterATaskAtItsRetroIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Retro)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"implementer:c", "tester:ct"}, agents: []claim.Agent{"impl-c", "test-c"}, state: record.TaskRunning,
			place: record.TaskPlace{Kind: record.PlaceRetro}})
	result := applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "c", "", []string{"implementer:c", "tester:ct", "reviewer:cr"})))
	if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || !slices.ContainsFunc(result.Refusal.Reasons, func(reason plan.Refusal) bool {
		return reason.Task == "c" && strings.Contains(reason.Reason, "is past its steps")
	}) {
		t.Fatalf("a version adding a step after c at its retro = %+v, want it refused naming c", result)
	}
}
