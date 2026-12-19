package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-6542's group-55 counterexample (noLostWork), on the engine: a later version gives the
// running task a and a new task b, and leaves out c, a task of the generation's plan that runs
// at its step (the Quint model's continuation task 4, which no registered plan value named). z
// needs a and c, so z is the task that merges. The engine's held plan is every task row of the
// generation (heldPlan), so the version removes c, and c runs: it is refused PLAN_REFUSED, naming c
// as a running task the version changes (plan.RunningTaskChanged), and nothing of it is written:
// c still runs at its step with its steps, and b is not added.
//
// The control is the same body with c waiting at no act (never started): the same version is taken
// and c is gone. So the refusal is c's running state's, and the test fails where an engine takes
// the removal of a running task.
func TestQuint6542ALaterVersionThatLeavesOutARunningTaskIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		state   record.TaskState
		place   record.TaskPlace
		refused bool
	}{
		{name: "running", state: record.TaskRunning, place: stepPlace(1), refused: true},
		{name: "control_waiting", state: record.TaskWaiting, refused: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, state: tc.state, place: tc.place},
				planTask{id: "z", steps: []string{"implementer:z"}, agents: []claim.Agent{"impl-z"}, needs: []string{"a", "c"}, state: record.TaskWaiting})
			apply := applyFacts(t, pool, engine)

			result := apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
				keyed(t, "a", "", []string{"implementer:a"}),
				keyed(t, "b", "", []string{"implementer:b"}),
				keyed(t, "z", "", []string{"implementer:z"}, "a", "b")))

			tasks := tasksOf(t, pool, engine, root.Key)
			if !tc.refused {
				mustTake(t, "version 2 without the waiting c", result)
				if _, ok := tasks["c"]; ok {
					t.Fatalf("the plan of %s holds c after version 2, taken, removed it", root.Key)
				}
				assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
				return
			}
			if want := intake.PlanRefused([]plan.Refusal{plan.RunningTaskChanged("c")}); !reflect.DeepEqual(result.Refusal, want) {
				t.Fatalf("version 2, which leaves out the running c, = %+v, want refused with the one reason of c, %+v", result.Refusal, want)
			}
			assertTask(t, tasks, "c", record.TaskRunning, stepPlace(1))
			assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
			if _, ok := tasks["b"]; ok {
				t.Fatalf("the plan of %s holds b after version 2 was refused", root.Key)
			}
			if got := stepWords(t, pool, engine, root.Key, "c"); !slices.Equal(got, []string{"implementer:c"}) {
				t.Fatalf("task c's steps after version 2 was refused = %v, want the steps it started with", got)
			}
		})
	}
}
