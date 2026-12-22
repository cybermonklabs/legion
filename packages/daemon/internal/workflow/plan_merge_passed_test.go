package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A later version of the plan that makes a task whose own steps passed the task that merges is
// taken while that task has not finished, and refused while it is done, naming it and changing
// nothing. Of a, `implementer:a`, and c, `implementer:c`, which needs a and so is the task that
// merges, version 2 removes c, which leaves a the one task no task needs:
//   - a passed its steps and waits for its attestation, and c was stopped by its owner: taken, and
//     c goes, since a has not finished and goes on to its retro and its merge; the issue then
//     stands short of done and verifying, with a's work not merged;
//   - a is done and c was stopped: refused, naming a, and c stays, since no version changes a
//     done task, which would never merge;
//   - a runs at its step and c waits: taken, since a's walk reads the plan in force and goes on to
//     its merge after its step.
//
// The faults: a version that gives the merge to a done task is taken, so the issue could reach
// done with a's work never merged (its control: compareVersion appending no reason of
// mergeMovedToPassed, under which the done case is taken); a version that gives the merge to a
// passed task is refused because it changes whether that task merges (its control:
// mergeMovedToPassed refusing a passed task, under which the first case is refused); and a taken
// version that leaves the passed a with no move to its merge, so the issue stands done.
func TestAVersionGivesTheMergeToAPassedTaskAndNotToADoneTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		a, c    record.TaskState
		cPlace  record.TaskPlace
		refused bool
	}{
		{name: "a passed task", a: record.TaskPassed, c: record.TaskStopped, cPlace: stepPlace(1)},
		{name: "a done task", a: record.TaskDone, c: record.TaskStopped, cPlace: stepPlace(1), refused: true},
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
			_, kept := tasksOf(t, pool, engine, root.Key)["c"]
			if !tc.refused {
				mustTake(t, "version 2", result)
				if kept {
					t.Fatal("the taken version kept the removed task c")
				}
				stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
				if at, _ := derivedStanding(issueOf(t, pool, engine, root.Key), walksOf(root.Key, stored)); at == phase.Done || at == phase.Verifying {
					t.Fatalf("%s stands in %s by its rows after version 2 gave the merge to a, whose work has not merged", root.Key, at)
				}
				return
			}
			if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || len(result.Refusal.Reasons) != 1 ||
				result.Refusal.Reasons[0].Task != "a" || !kept {
				t.Fatalf("version 2 = %+v (refusal %+v), c kept %t; want PLAN_REFUSED naming a alone, and c kept", result, result.Refusal, kept)
			}
		})
	}
}
