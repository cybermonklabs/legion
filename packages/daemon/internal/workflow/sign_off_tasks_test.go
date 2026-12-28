package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestASignOffNamesItsTask(t *testing.T) {
	t.Parallel()
	accepting := []string{"implementer", "acceptance:owner", "tester"}

	t.Run("two tasks at acceptance", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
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

	t.Run("the judgement reads the named task", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: accepting, agents: []claim.Agent{"implementer", "", "tester"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: accepting, agents: []claim.Agent{"implementer-2", "", "test-c"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "d", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"a", "b", "c"}, state: record.TaskWaiting})
		judge := func(task string) (*intake.Refusal, bool) {
			t.Helper()
			fact := rootsSignOff(t, pool, engine, root.Key)
			fact.Task = task
			var refusal *intake.Refusal
			var accepts bool
			if err := pgx.BeginTxFunc(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
				var err error
				refusal, accepts, err = engine.SignOffRefusal(context.Background(), tx, fact)
				return err
			}); err != nil {
				t.Fatalf("judge the sign-off of task %q read-only: %v", task, err)
			}
			return refusal, accepts
		}
		for _, tc := range []struct{ task, code string }{{"", "TASK_REQUIRED"}, {"c", "TASK_NOT_AT_PHASE"}} {
			if refusal, accepts := judge(tc.task); refusal == nil || refusal.Code != tc.code || accepts {
				t.Fatalf("the judgement of a sign-off of task %q = %+v, accepts %v; want %s, accepts false", tc.task, refusal, accepts, tc.code)
			}
		}
		if refusal, accepts := judge("a"); refusal != nil || accepts {
			t.Fatalf("the judgement of the sign-off of a = %+v, accepts %v; want none, accepts false: a's acceptance comes before its tester", refusal, accepts)
		}
	})

	t.Run("one of two tasks at acceptance, no task named", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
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

		outside := rootsSignOff(t, pool, engine, root.Key)
		mustRefuse(t, "a sign-off outside accepting naming no task", apply("sign-off-outside-none", outside),
			"SIGNOFF_OUTSIDE_ACCEPTING", "LEGION-208 is in phase testing, not accepting; this sign-off changed nothing")
		outside.Task = "a"
		mustRefuse(t, "a sign-off outside accepting naming a", apply("sign-off-outside-a", outside),
			"TASK_NOT_AT_PHASE", "task a of LEGION-208 stands at testing, not at accepting.")
	})
}
