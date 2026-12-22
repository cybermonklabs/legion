package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A later version of the plan that makes a task whose own steps passed a task that merges by itself
// is taken, whatever the task's standing, and the task's merge is owed. Of a, `implementer:a`, and
// c, `implementer:c`, which needs a and so merges by itself, version 2 removes c, which leaves a
// needed by no task:
//   - a passed its steps and waits for its attestation, and c was stopped by its owner;
//   - a is done, its work never merged, and c was stopped;
//   - a runs at its step and c waits.
//
// Each is taken, c goes, and the issue does not stand done or verifying by its rows: a's work has
// not merged, so its merge is owed.
//
// The faults: a version refused because it changes whether a task that passed its steps merges (its
// control: compareVersion with the release before's mergeMovedToPassed, under which the passed and
// the done rows are refused), and a taken version that leaves a with no move to its merge, so the
// issue stands done with a's work never merged.
func TestAVersionGivesTheMergeToATaskThatPassedItsSteps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		a, c   record.TaskState
		cPlace record.TaskPlace
	}{
		{name: "a passed task", a: record.TaskPassed, c: record.TaskStopped, cPlace: stepPlace(1)},
		{name: "a done task whose work never merged", a: record.TaskDone, c: record.TaskStopped, cPlace: stepPlace(1)},
		{name: "a running task", a: record.TaskRunning, c: record.TaskWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: tc.a, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: tc.c, place: tc.cPlace})
			result := applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
				keyed(t, "a", "", []string{"implementer:a"})))
			mustTake(t, "version 2", result)
			if _, kept := tasksOf(t, pool, engine, root.Key)["c"]; kept {
				t.Fatal("the taken version kept the removed task c")
			}
			stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
			if at, _ := derivedStanding(issueOf(t, pool, engine, root.Key), walksOf(root.Key, stored)); at == phase.Done || at == phase.Verifying {
				t.Fatalf("%s stands in %s by its rows after version 2 made a merge by itself, whose work has not merged", root.Key, at)
			}
		})
	}
}

// A later version that makes two tasks that passed their steps merge by themselves, on a plan that
// does not attest, opens both merges at once, and the two mergers share the merger's one agent: of
// a and e, each `implementer:<id>` and passed, and d, which needs both and was stopped, version 2
// removes d. Both are taken to their merges, running; a's merger starts, and e's start waits for the
// merger's agent (D4: a merge reserves its merger's agent, so a second merge waits for the first to
// release it), recorded on e's row, with nothing of e's merge started.
//
// The fault it catches is a second owed merge whose merger starts at once beside the first (its
// control: oweVersionMerges starting each merger as a start the core already owed, which the core
// does not judge, under which the merger starts twice).
func TestAVersionThatOpensTwoMergesStartsOneMergerAndTheOtherWaitsForItsAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer:e"}, agents: []claim.Agent{"impl-e"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer:d"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a", "e"}, state: record.TaskStopped, place: stepPlace(1)})
	mustTake(t, "version 2, which removes d", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"implementer:a"}),
		keyed(t, "e", "", []string{"implementer:e"}))))
	starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger)
	if len(starts) != 1 {
		t.Fatalf("the merger's starts on %s = %+v, want one: a's merge runs on the merger's agent, and e's waits for it", root.Key, starts)
	}
	assertStartOf(t, starts[0], "a")
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", merge, record.StepWaitNone)
	assertWaits(t, tasks, "e", merge, record.StepWaitAgent)
	if tasks["e"].StepWaitSince == nil {
		t.Fatalf("task e of %s waits for the merger's agent with no moment recorded, want step_wait_since set", root.Key)
	}
	assertNothingStarted(t, pool, root.Key, "e", merge)
}
