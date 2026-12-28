package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
			if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || len(result.Refusal.Reasons) != 1 ||
				result.Refusal.Reasons[0].Task != "a" || !kept {
				t.Fatalf("version 2 = %+v (refusal %+v), c kept %t; want PLAN_REFUSED naming a alone, and c kept", result, result.Refusal, kept)
			}
		})
	}
}
