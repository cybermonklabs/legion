package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The owner names the task its sign-off and its move back are of: of a plan with two tasks at
// acceptance (a and b each at their owner's acceptance in `implementer acceptance:owner tester`, c
// implementing, and d, which needs all three, waiting), a sign-off that names no task is refused
// TASK_REQUIRED, naming a and b, and one that names c, which implements, or z, which the plan does
// not hold, TASK_NOT_AT_PHASE; none moves anything. The sign-off of a moves a to its tester and
// leaves b at its acceptance. With b alone at acceptance, a move back of a, now testing, is refused
// TASK_NOT_AT_PHASE, and a move back that names no task moves b back to its implementer while a
// tests; a sign-off that names no task with one of two tasks at acceptance moves that one task.
//
// Of a plan of one task, a sign-off at acceptance moves the task whether or not it names the task,
// a sign-off that names no task outside acceptance is refused SIGNOFF_OUTSIDE_ACCEPTING as on the
// base, and one that names a task not at acceptance (or absent from the plan) is refused
// TASK_NOT_AT_PHASE and moves nothing.
//
// The fault it catches is an owner's call that acts on whichever task the issue's own phase reads
// (its control, p5-signoff-phase.patch: signOff acting on the issue's own phase, implementing while
// c implements, so the call that names no task is refused SIGNOFF_OUTSIDE_ACCEPTING, not
// TASK_REQUIRED).
func TestASignOffNamesItsTask(t *testing.T) {
	t.Parallel()
	accepting := []string{"implementer", "acceptance:owner", "tester"}

	t.Run("two tasks at acceptance", func(t *testing.T) {
		pool := migratedPool(t)
		engine := definingAgents(returnEngine())
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: accepting, agents: []claim.Agent{"implementer", "", "tester"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: accepting, agents: []claim.Agent{"implementer-2", "", "test-c"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "d", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"a", "b", "c"}, state: record.TaskWaiting})
		apply := applyFacts(t, pool, engine)

		signOff := rootsSignOff(t, pool, engine, root.Key)
		mustRefuse(t, "a sign-off that names no task", apply("sign-off-none", signOff),
			"TASK_REQUIRED", "tasks a, b of LEGION-208 each stand at accepting: name the task with task.")
		signOff.Task = "c"
		mustRefuse(t, "a sign-off of c", apply("sign-off-c", signOff),
			"TASK_NOT_AT_PHASE", "task c of LEGION-208 stands at implementing, not at accepting.")
		signOff.Task = "z"
		mustRefuse(t, "a sign-off of z", apply("sign-off-z", signOff),
			"TASK_NOT_AT_PHASE", "the plan of LEGION-208 holds no task z, so it stands at no accepting.")
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))

		signOff = rootsSignOff(t, pool, engine, root.Key)
		signOff.Task = "a"
		mustTake(t, "the sign-off of a", apply("sign-off-a", signOff))
		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(3))
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))

		back := rootsMoveBack(t, pool, engine, root.Key, phase.Implementing, "the evidence does not cover the migration")
		back.Task = "a"
		mustRefuse(t, "a move back of a", apply("back-a", back),
			"TASK_NOT_AT_PHASE", "task a of LEGION-208 stands at testing, not at accepting.")
		back.Task = ""
		mustTake(t, "a move back that names no task", apply("back-none", back))
		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(3))
	})

	t.Run("one of two tasks at acceptance, no task named", func(t *testing.T) {
		pool := migratedPool(t)
		engine := definingAgents(returnEngine())
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: accepting, agents: []claim.Agent{"implementer", "", "tester"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: accepting, agents: []claim.Agent{"implementer-2", "", "test-c"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		apply := applyFacts(t, pool, engine)

		mustTake(t, "a sign-off that names no task", apply("sign-off-one", rootsSignOff(t, pool, engine, root.Key)))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(3))
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	})

	t.Run("plan of one task, no task named", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Accepting)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: accepting, agents: []claim.Agent{"implementer", "", "tester"}, state: record.TaskRunning, place: stepPlace(2)})
		apply := applyFacts(t, pool, engine)

		mustTake(t, "a sign-off that names no task", apply("sign-off-one-unnamed", rootsSignOff(t, pool, engine, root.Key)))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(3))
	})

	t.Run("plan of one task, task named and not at acceptance", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Accepting)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: accepting, agents: []claim.Agent{"implementer", "", "tester"}, state: record.TaskRunning, place: stepPlace(2)})
		apply := applyFacts(t, pool, engine)

		signOff := rootsSignOff(t, pool, engine, root.Key)
		signOff.Task = "b"
		mustRefuse(t, "a sign-off naming an unknown task", apply("sign-off-unknown", signOff),
			"TASK_NOT_AT_PHASE", "the plan of LEGION-208 holds no task b, so it stands at no accepting.")
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))

		signOff = rootsSignOff(t, pool, engine, root.Key)
		signOff.Task = "a"
		mustTake(t, "a sign-off naming its one task", apply("sign-off-named", signOff))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(3))

		// Outside accepting: no task named is refused SIGNOFF_OUTSIDE_ACCEPTING as on the base;
		// naming the task itself is refused TASK_NOT_AT_PHASE.
		outside := rootsSignOff(t, pool, engine, root.Key)
		mustRefuse(t, "a sign-off outside accepting naming no task", apply("sign-off-outside-none", outside),
			"SIGNOFF_OUTSIDE_ACCEPTING", "LEGION-208 is in phase testing, not accepting; this sign-off changed nothing")
		outside.Task = "a"
		mustRefuse(t, "a sign-off outside accepting naming a", apply("sign-off-outside-a", outside),
			"TASK_NOT_AT_PHASE", "task a of LEGION-208 stands at testing, not at accepting.")
	})
}
