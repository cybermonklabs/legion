package workflow

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A later version of the plan that makes a task whose own steps passed the task that merges is
// refused, naming that task, and changes nothing. Of a, `implementer:a`, and c, `implementer:c`,
// which needs a and so is the task that merges, version 2 removes c, which leaves a the one task
// no task needs:
//   - a passed its steps and waits for its attestation, and c was stopped by its owner: refused,
//     naming a, and c stays;
//   - a is done and c was stopped: refused the same way;
//   - a runs at its step and c waits: taken, since a's walk reads the plan in force and goes on to
//     its merge after its step.
//
// The refusal's one reason is intake.MergeMovedToPassedTask's, and it says what the guard reads
// (mergeMovedToPassed): a passed its own steps, and the version changes which task merges. The
// guard reads no merge history, so the reason says nothing of whether a's work merged: a done
// task's may have merged in an earlier change.
//
// The fault: the version was taken, a stayed passed or done, which no move takes to a merge step
// and the issue's phase passes over, so the issue could reach done with a's work never merged (its
// control: compareVersion appending no reason of mergeMovedToPassed, under which the first two
// cases are taken).
func TestAVersionThatGivesTheMergeToAPassedTaskIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		a, c    record.TaskState
		cPlace  record.TaskPlace
		refused bool
	}{
		{name: "a passed task", a: record.TaskPassed, c: record.TaskStopped, cPlace: stepPlace(1), refused: true},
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
				return
			}
			want := []plan.Refusal{intake.MergeMovedToPassedTask("a")}
			if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || !reflect.DeepEqual(result.Refusal.Reasons, want) || !kept {
				t.Fatalf("version 2 = %+v (refusal %+v), c kept %t; want PLAN_REFUSED with the one reason %+v, and c kept", result, result.Refusal, kept, want)
			}
			if reason := result.Refusal.Reasons[0].Reason; !strings.Contains(reason, "task a already passed its own steps") ||
				!strings.Contains(reason, "this version changes which task merges") || strings.Contains(reason, "never merge") {
				t.Fatalf("the reason %q, want it to say that a already passed its own steps and that the version changes which task merges, "+
					"and nothing of whether a's work merged", reason)
			}
		})
	}
}
