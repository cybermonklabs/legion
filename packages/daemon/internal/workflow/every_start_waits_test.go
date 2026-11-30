package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// agentStartsOf is every queued start of key's outbox that names the claim of agent on key,
// oldest first.
func agentStartsOf(t *testing.T, pool *pgxpool.Pool, key string, agent claim.Agent) []record.SuperviseRequest {
	t.Helper()
	want := agentClaim(t, key, agent)
	var starts []record.SuperviseRequest
	for _, start := range superviseRowsOf(t, pool, key, "start") {
		if start.Claim == want {
			starts = append(starts, start)
		}
	}
	return starts
}

// Every place a step starts waits when another task's running step holds its agent (Engine.start,
// waitForAgent): in each row two tasks share agent k, x's step runs for k and the row's place
// starts y's step of k, leaving one start of k (x's) and y waiting for k (plan_tasks.step_wait =
// 'agent' with its moment, no start counted and no step record of it).
//
// Engine.start has six callers:
//   - tasks.go:143 (Engine.startReady): a task's first start ("startReady");
//   - engine.go:3781 (Engine.transition): a transition to the next step ("transition"), a move
//     back ("move back"), and a retry of a held review whose round settles ("retry");
//   - plan_stop.go:457 (Engine.startAtFirstStep): the restart of a stopped task at its first step
//     ("restart");
//   - run_end.go:220 (Engine.handOn): the settle's hand-on of a freed agent ("settle's hand-on");
//   - awaiting_children.go:810 (Engine.ReturnFromChildren): the return from a wait on open
//     children ("return from children");
//   - retro_hold.go:314 (Engine.StartHeldRetro): the release of a parent held before its retro
//     ("release of a held retro").
//
// An ordinary retry (retryOrEscalate -> retryHold -> retryPhase -> restart) does not call
// Engine.start: a held task still holds its agent in RunningSteps (pods.RunningColumn keeps
// state in ('running', 'held') and step_wait = ”), so no other task can hold that agent while
// the task is held. The one path from retryOrEscalate to Engine.start is a retry of a task held
// from reviewing whose review round is already decided (retryPhase -> settleRound -> transition
// at engine.go:3781), which the "retry" row drives.
//
// In production a parent held before its retro cannot meet another task running its agent: only
// the unique sink (StoredPlan.MergingTask) has a retro, every other task is needed by it, and
// issuePhaseOfTasks leaves record.HeldForChildren false while another task runs or is held at an
// earlier phase. The "release of a held retro" row seeds that held-for-children parent and held
// retro task directly so the fixture reaches retro_hold.go:314 with x running on k.
//
// The fault it catches is any start of a step that bypasses waitForAgent (its controls,
// p5-every-start-restart.patch and p5-every-start-transition.patch: plan_stop.go:457 or
// engine.go:3781 calling a copy of Engine.start without waitForAgent, failing its own row).
func TestEveryStartOfAStepWaitsForABusyAgent(t *testing.T) {
	t.Parallel()
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	for _, tc := range []struct {
		name           string
		xPlace, yPlace record.TaskPlace
		drive          func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue
	}{
		{
			name:   "startReady",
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
			name:   "transition",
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
				taskMoves(t, pool, engine, root.Key, "y", TriggerImplementationReady, "")
				return root
			},
		},
		{
			name:   "move back",
			xPlace: stepPlace(1),
			yPlace: stepPlace(1),
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				root := stepRoot(t, pool, phase.Admitted)
				seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
					keyedTask{id: "y", steps: []string{"implementer:k", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
					keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
				firstStep(t, pool, engine, root.Key)
				ownersMoveBack(t, pool, engine, root.Key, "y", "the owner sends the work back")
				return root
			},
		},
		{
			name:   "restart",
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
				firstStep(t, pool, engine, root.Key)
				mustTake(t, "version 2 restarts y", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
					plan.Task{ID: "x", Text: "Do x.", Steps: []plan.Step{{Role: "implementer", Key: "k"}}},
					plan.Task{ID: "y", Text: "Do y. Again.", Steps: []plan.Step{{Role: "implementer", Key: "k"}}},
					plan.Task{ID: "z", Text: "Do z.", Needs: []string{"x", "y"}, Steps: []plan.Step{{Role: "reviewer"}}})))
				return root
			},
		},
		{
			name:   "retry",
			xPlace: stepPlace(1),
			yPlace: stepPlace(1),
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				root := stepRoot(t, pool, phase.Admitted)
				seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
					keyedTask{id: "y", steps: []string{"implementer:k", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
					keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
				firstStep(t, pool, engine, root.Key)
				seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer,
					Claim: agentClaim(t, root.Key, "reviewer"), StepTask: "y", StepPlace: 2,
					Decision: &record.ReviewDecision{State: "changes_requested", Body: "fix it"}})
				apply := applyFacts(t, pool, engine)
				mustTake(t, "y's reviewer fails", apply("y-reviewer-failed", failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer")))
				mustTake(t, "the retry of y settles its review round", apply("retry-y",
					intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Task: "y", Reason: "try y again"}))
				return root
			},
		},
		{
			name:   "settle's hand-on",
			xPlace: stepPlace(1),
			yPlace: stepPlace(1),
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				root := stepRoot(t, pool, phase.Implementing)
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "s", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
					keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
					keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
					keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"s", "x", "y"}, state: record.TaskWaiting})
				t1, t2 := stepClock.Add(-2*time.Hour), stepClock.Add(-time.Hour)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					if err := record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "x", record.StepWaitAgent, &t1); err != nil {
						return err
					}
					return record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "y", record.StepWaitAgent, &t2)
				})
				taskMoves(t, pool, engine, root.Key, "s", TriggerImplementationReady, "")
				return root
			},
		},
		{
			name:   "return from children",
			xPlace: stepPlace(2),
			yPlace: stepPlace(2),
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				definingAgents(engine)
				root := stepRoot(t, pool, phase.Admitted)
				seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "x", steps: []string{"implementer:impl-a", "tester:k"}, state: record.TaskWaiting},
					keyedTask{id: "y", steps: []string{"implementer:impl-b", "tester:k"}, state: record.TaskWaiting},
					keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
				firstStep(t, pool, engine, root.Key)
				mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
				taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")
				taskMoves(t, pool, engine, root.Key, "y", TriggerImplementationReady, "")
				returnsFromChildren(t, pool, engine, root.Key)
				return root
			},
		},
		{
			name:   "release of a held retro",
			xPlace: stepPlace(1),
			yPlace: retro,
			drive: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				root := stepRoot(t, pool, phase.Admitted)
				seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
				seedTreeLifecycle(t, pool, root.Key)
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
					keyedTask{id: "y", steps: []string{"implementer:k", "reviewer"}, needs: []string{"x"}, state: record.TaskWaiting})
				firstStep(t, pool, engine, root.Key)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					st := record.NewStore()
					if err := st.MoveTask(t.Context(), tx, root.Key, root.Generation, "y", retro, record.TaskRunning); err != nil {
						return err
					}
					if err := st.HoldTask(t.Context(), tx, root.Key, root.Generation, "y", record.HoldForChildren); err != nil {
						return err
					}
					_, err := tx.Exec(t.Context(), `update issues set phase = 'held', held_from = 'retro', hold_reason = 'children' where key = $1`, root.Key)
					return err
				})
				var started bool
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					issue, err := engine.store.Issue(ctx, tx, root.Key)
					if err != nil {
						return err
					}
					started, err = engine.StartHeldRetro(ctx, tx, *issue)
					return err
				})
				if !started {
					t.Fatalf("StartHeldRetro(%s) = false, want true: y's held retro should be released to start and wait for k", root.Key)
				}
				return root
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := tc.drive(t, pool, engine)

			starts := agentStartsOf(t, pool, root.Key, "k")
			if len(starts) != 1 {
				t.Fatalf("the starts of agent k on %s = %+v, want one: x's step runs for k, and y's waits", root.Key, starts)
			}
			assertStartOf(t, starts[0], root.Key, "x", "k")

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
