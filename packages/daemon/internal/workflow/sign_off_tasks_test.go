package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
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
// The sign_off route's judgement (SignOffRefusal), which it reads before it writes anything in
// Dispatch, reads the named task as the fact does: of the same plan, one that names no task is
// refused TASK_REQUIRED, one that names c TASK_NOT_AT_PHASE, and the sign-off of a is refused
// nothing and accepts nothing, since a's acceptance comes before its tester.
//
// Of a plan of one task, a sign-off at acceptance moves the task whether or not it names the task,
// a sign-off that names no task outside acceptance is refused SIGNOFF_OUTSIDE_ACCEPTING as on the
// base, and one that names a task not at acceptance (or absent from the plan) is refused
// TASK_NOT_AT_PHASE and moves nothing.
//
// The fault it catches is an owner's call that acts on whichever task the issue's own phase reads
// (its control: signOff acting on the issue's own phase, implementing while c implements, so the
// call that names no task is refused SIGNOFF_OUTSIDE_ACCEPTING, not TASK_REQUIRED), and so is a
// judgement that reads that phase in place of the named task.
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

func TestAnOwnersSignOffReportsItsJoinedAcceptance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		named, lead bool
		pushed      bool
	}{
		{name: "unnamed task"},
		{name: "named task", named: true},
		{name: "acceptance leads", lead: true},
		{name: "the head changes after sign-off", pushed: true},
		{name: "the head changes when acceptance leads", lead: true, pushed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testerPlace, acceptancePlace := 3, 4
			if tc.lead {
				acceptancePlace, testerPlace = 3, 4
			}
			pool, engine, root := joinRootWith(t, func(pool *pgxpool.Pool, key string, generation uint64) {
				version := record.PlanVersion{Issue: key, Generation: generation, Source: record.PlanSourceDefault, GivenAt: stepClock}
				task := record.PlanTask{Issue: key, Generation: generation, Task: plan.DefaultTask, StepsByDefault: true, State: record.TaskWaiting}
				steps := reviewJoinSteps(key, generation, task.Task, false)
				steps[3] = steps[4]
				if tc.lead {
					steps[2], steps[3] = steps[3], steps[2]
				}
				steps[2].Position, steps[2].Together = 3, false
				steps[3].Position, steps[3].Together = 4, true
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().PutPlan(t.Context(), tx, version, []record.PlanTask{task}, steps[:4])
				})
			})
			implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
			initial := noticesOf(t, pool, root.Key, record.OwnerStepNotice)
			if len(initial) != 1 || initial[0].OwnerStep == nil || initial[0].OwnerStep.Place != acceptancePlace {
				t.Fatalf("joined acceptance at place %d has owner notices %+v; want one owner-step notice at that place", acceptancePlace, initial)
			}
			fact := rootsSignOff(t, pool, engine, root.Key)
			if tc.named {
				fact.Task = plan.DefaultTask
			}
			if err := pgx.BeginTxFunc(t.Context(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
				refusal, accepts, err := engine.SignOffRefusal(t.Context(), tx, fact)
				if err == nil && (refusal != nil || accepts) {
					t.Errorf("sign-off judgement = %+v, accepts %v; want no refusal and no issue acceptance before the tester reports", refusal, accepts)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			applyRefusingNothing(t, pool, engine, fact)
			if task := taskOf(t, pool, engine, root.Key); task.Place != stepPlace(3) || !slices.Equal(task.JoinReported, []int{acceptancePlace}) {
				t.Fatalf("after sign-off, task is at %+v with joined reports %v; want place 3 and only the acceptance report at %d", task.Place, task.JoinReported, acceptancePlace)
			}
			if tc.pushed {
				seedPR(t, pool, joinPullRequest(root.Key, headTwo))
				testerReports(t, pool, engine, root.Key, "pass", headTwo, "test-2", 0)
				if task := taskOf(t, pool, engine, root.Key); task.Place != stepPlace(3) || !slices.Equal(task.JoinReported, []int{testerPlace}) {
					t.Fatalf("after passing on the new head, task is at %+v with joined reports %v; want only the tester's report at %d, pending a new sign-off", task.Place, task.JoinReported, testerPlace)
				}
				if notices := noticesOf(t, pool, root.Key, record.OwnerStepNotice); len(notices) != 2 || notices[1].OwnerStep == nil ||
					notices[1].OwnerStep.Place != acceptancePlace || notices[1].OwnerStep.Starts <= initial[0].OwnerStep.Starts {
					t.Fatalf("joined acceptance on the new head has notices %+v; want a new owner-step run at place %d", notices, acceptancePlace)
				}
				applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, root.Key))
			} else {
				testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
			}
			if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Merging {
				t.Fatalf("after both reports, %s stands at %s; want merging", root.Key, got.Phase)
			}
		})
	}
}
