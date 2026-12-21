package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Every place a step starts waits when another task's running step holds its agent (Engine.start,
// which hands the start to the workflow core, and the core's wait): in each row two tasks share agent k, x's step runs for k and the row's place
// starts y's step of k, leaving one start of the row's role, the role of k's steps (x's), and y
// waiting for k (plan_tasks.step_wait = 'agent' with its moment, no start counted and no step
// record of it). A start names the claim of its role (record.SuperviseClaimNamed), and no step of
// a row but k's is of the row's role, so the starts of that role are k's.
//
// The table reaches the start of a ready task, a promoted member, a transition to the next step,
// a move back, the return from a review that requested changes, the core's hand-on to a waiting
// step, and reconciliation of a saved child wait. A claim retry of an entered step only resends
// its own entry; it does not settle a review or start the next step. In the return row, y has a
// saved child wait in an owner plan, not a wait created by filing the child. Ending the child wait
// still cannot start y on k.
//
// The fault it catches is any start of a step that the workflow core does not decide (its
// controls: Engine.startAtFirstStep or Engine.transition calling a copy of Engine.start that makes
// the start where the engine stands rather than handing it to the core, failing its own row).
func TestEveryStartOfAStepWaitsForABusyAgent(t *testing.T) {
	t.Parallel()
	// These rows seed y already running or stopped, so the issue is past admitted. Start the
	// waiting x through the ready-task producer, as a plan update does, rather than reopen the
	// gate, which correctly starts nothing once a task has left admitted.
	startWaiting := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
		t.Helper()
		onTask(t, pool, engine, key, "x", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
			return engine.startReady(ctx, tx, s.issue, s.plan, "", "the plan has a waiting task")
		})
		joinsEnd(t, pool, engine, key)
	}
	for _, tc := range []struct {
		name           string
		role           claim.Role
		xPlace, yPlace record.TaskPlace
		drive          func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue
	}{
		{
			name:   "startReady",
			role:   claim.RoleImplementer,
			xPlace: stepPlace(1),
			yPlace: stepPlace(1),
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				root := stepRoot(t, pool, phase.Admitted)
				seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
					keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting},
					keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
				firstStep(t, pool, engine, root.Key)
				return root
			},
		},
		{
			name:   "promoted member",
			role:   claim.RoleImplementer,
			xPlace: stepPlace(1),
			yPlace: stepPlace(1),
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				root := stepRoot(t, pool, phase.Admitted)
				seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
					keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting},
					keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
				firstStep(t, pool, engine, root.Key)
				onTask(t, pool, engine, root.Key, "y", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					held, err := engine.StartPromotedWorker(ctx, tx, s, claim.RoleImplementer, false, nil)
					if err == nil && held {
						t.Fatal("promotion held the member for children instead of waiting for its agent")
					}
					return err
				})
				return root
			},
		},
		{
			name:   "transition",
			role:   claim.RoleTester,
			xPlace: stepPlace(1),
			yPlace: stepPlace(2),
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				root := stepRoot(t, pool, phase.Admitted)
				seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "x", steps: []string{"tester:k"}, state: record.TaskWaiting},
					keyedTask{id: "y", steps: []string{"implementer", "tester:k"}, state: record.TaskWaiting},
					keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
				firstStep(t, pool, engine, root.Key)
				seedTaskPRs(t, pool, root.Key, "y")
				taskMoves(t, pool, engine, root.Key, "y", TriggerImplementationReady, "")
				return root
			},
		},
		{
			name:   "move back",
			role:   claim.RoleImplementer,
			xPlace: stepPlace(1),
			yPlace: stepPlace(1),
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				root := stepRoot(t, pool, phase.Admitted)
				seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
					keyedTask{id: "y", steps: []string{"implementer:k", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
					keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
				startWaiting(t, pool, engine, root.Key)
				ownersMoveBack(t, pool, engine, root.Key, "y", "the owner sends the work back")
				return root
			},
		},
		{
			name:   "restart",
			role:   claim.RoleImplementer,
			xPlace: stepPlace(1),
			yPlace: stepPlace(1),
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				root := stepRoot(t, pool, phase.Admitted)
				seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
					keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
					keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
				stopTasks(t, pool, root.Key, root.Generation, "y")
				startWaiting(t, pool, engine, root.Key)
				mustTake(t, "version 2 restarts y", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
					plan.Task{ID: "x", Text: "Do x.", Steps: []plan.Step{{Role: "implementer", Key: "k"}}},
					plan.Task{ID: "y", Text: "Do y. Again.", Steps: []plan.Step{{Role: "implementer", Key: "k"}}},
					plan.Task{ID: "z", Text: "Do z.", Needs: []string{"x", "y"}, Steps: []plan.Step{{Role: "reviewer"}}})))
				return root
			},
		},
		{
			name:   "requested changes",
			role:   claim.RoleImplementer,
			xPlace: stepPlace(1),
			yPlace: stepPlace(1),
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				root := stepRoot(t, pool, phase.Admitted)
				seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
					keyedTask{id: "y", steps: []string{"implementer:k", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
					keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
				startWaiting(t, pool, engine, root.Key)
				// y, seeded running with no branch on its row, works on the issue's own branch, so its own
				// pull request is the root's #42 there (record.PlanTask.BranchOf, ownPullRequest).
				mustTake(t, "the review on y's own pull request asks for changes", applyFacts(t, pool, engine)("changes-y",
					intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "changes_requested",
						CommitID: "head", Author: "a-writer", AuthorCanWrite: true, Body: "fix it", SubmittedAt: stepClock}))
				return root
			},
		},
		{
			name:   "settle's hand-on",
			role:   claim.RoleImplementer,
			xPlace: stepPlace(1),
			yPlace: stepPlace(1),
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				root := stepRoot(t, pool, phase.Implementing)
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "s", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
					keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
					keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting},
					keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"s", "x", "y"}, state: record.TaskWaiting})
				coreWait(t, pool, engine, root.Key, "x", stepPlace(1), claim.RoleImplementer)
				coreWait(t, pool, engine, root.Key, "y", stepPlace(1), claim.RoleImplementer)
				seedTaskPRs(t, pool, root.Key, "s")
				taskMoves(t, pool, engine, root.Key, "s", TriggerImplementationReady, "")
				return root
			},
		},
		{
			name:   "return from children",
			role:   claim.RoleTester,
			xPlace: stepPlace(2),
			yPlace: stepPlace(2),
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				root := stepRoot(t, pool, phase.Implementing)
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "x", steps: []string{"implementer:ia", "tester:k"}, state: record.TaskRunning, place: stepPlace(1)},
					keyedTask{id: "y", steps: []string{"implementer:ib", "tester:k", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
					keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
				seedTaskPRs(t, pool, root.Key, "x", "y")
				mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
				// An owner plan only has this wait if it was already saved. Seed it
				// before taskMoves boots, so boot does not record y as running.
				cwOwnedWait(t, pool, root.Key, "y", phase.Testing, phase.Implementing, "in_progress")
				taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")
				assertNothingStarted(t, pool, root.Key, "y", stepPlace(2))
				mirrorChild(t, pool, cwChild, root.Key, "done", 2)
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					issue, err := engine.store.Issue(ctx, tx, root.Key)
					if err != nil {
						return err
					}
					if issue == nil || issue.ChildrenWait == nil {
						t.Fatal("premise: y has no saved child wait")
					}
					moved, err := engine.ReconcileChildrenWait(ctx, tx, *issue, nil)
					if err == nil && !moved {
						t.Fatal("reconciliation did not release y's saved start after the child finished")
					}
					return err
				})
				joinsEnd(t, pool, engine, root.Key)
				return root
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := tc.drive(t, pool, engine)

			starts := roleStartsOf(t, pool, root.Key, tc.role)
			if len(starts) != 1 {
				t.Fatalf("the starts of the %s, agent k's role, on %s = %+v, want one: x's step runs for k, and y's waits", tc.role, root.Key, starts)
			}
			assertStartOf(t, starts[0], "x")

			tasks := tasksOf(t, pool, engine, root.Key)
			assertWaits(t, tasks, "x", tc.xPlace, record.StepWaitNone)
			assertWaits(t, tasks, "y", tc.yPlace, record.StepWaitAgent)
			if tasks["y"].StepWaitSince == nil {
				t.Fatalf("task y of %s waits for its agent with no moment recorded, want step_wait_since set", root.Key)
			}
			assertNothingStarted(t, pool, root.Key, "y", tc.yPlace)
		})
	}
}
