package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// openRunsOf is the place of each open run of key, as the store holds them (step_starts).
func openRunsOf(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select kind || ':' || place from step_starts where issue = $1 and run = 'open' order by kind, place`, key)
	if err != nil {
		t.Fatalf("read the open runs of %s: %v", key, err)
	}
	places, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the open runs of %s: %v", key, err)
	}
	return places
}

// obligationsOf is the kind of each obligation the workflow core holds open for task of key
// (core_live_obligations), sorted.
func obligationsOf(t *testing.T, pool *pgxpool.Pool, key, task string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select kind from core_live_obligations where core = $1 and issue = $2 and subject like $3 order by kind`,
		workflowcore.Name, key, key+"/"+task+"/%")
	if err != nil {
		t.Fatalf("read the open obligations of %s's task %s: %v", key, task, err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the open obligations of %s's task %s: %v", key, task, err)
	}
	return kinds
}

// recordedSettles is a door to the workflow core that settles nothing and keeps each issue the
// engine's settle of a fact hands it; every other event goes through door.
type recordedSettles struct {
	CoreEvents
	settled []string
}

func (r *recordedSettles) Settle(_ context.Context, _ pgx.Tx, issue, _ string) error {
	r.settled = append(r.settled, issue)
	return nil
}

// The engine's settle of a fact settles none of the objects of an issue the fact wrote, which are
// the workflow core's: LEGION-208's run of implementing, which the boot opened, is over once the
// issue stands in testing, and a fact that writes the issue hands it to the core (CoreEvents.Settle),
// which ends that run. With a door that settles nothing (the control), the run stays open after the
// fact: nothing of the engine's own settle ended it, so the engine is no second settler of it.
func TestTheEnginesSettleLeavesAnIssuesOwnRunToTheCore(t *testing.T) {
	t.Parallel()
	for _, core := range []bool{true, false} {
		name := "a door that settles nothing"
		if core {
			name = "the core's door"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := stepEngine(nil)
			root := stepRoot(t, pool, phase.Implementing)
			seedAt(t, pool, root, phase.Implementing)
			bootBefore(t, pool, engine)
			if open := openRunsOf(t, pool, root.Key); !slices.Contains(open, "step:2") {
				t.Fatalf("the open runs of %s = %v, want its run of implementing (step 2)", root.Key, open)
			}
			door := &recordedSettles{CoreEvents: engine.coreEvents}
			if !core {
				engine.UseCoreEvents(door)
			}
			execSQL(t, pool, `update issues set phase = 'testing' where key = $1`, root.Key)
			execSQL(t, pool, `update plan_tasks set position = 3 where issue = $1 and task = 'default'`, root.Key)
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				return engine.WriteIssue(ctx, tx, *issue)
			})
			open := openRunsOf(t, pool, root.Key)
			if core {
				if slices.Contains(open, "step:2") {
					t.Fatalf("the open runs of %s after the fact = %v, want its run of implementing ended by the core", root.Key, open)
				}
				return
			}
			if !slices.Equal(door.settled, []string{root.Key}) {
				t.Fatalf("the engine's settle handed the core %v, want %s, the issue the fact wrote", door.settled, root.Key)
			}
			if !slices.Contains(open, "step:2") {
				t.Fatalf("the open runs of %s after the fact = %v, want its run of implementing still open: the engine's settle ended a run of an issue the core settles", root.Key, open)
			}
		})
	}
}

// The workflow core reads whether a tree runs nothing yet (State.TreeWaits) from the tree's root at
// each load, never from a copy it kept: LEGION-208, held before its retro for its children with no
// child left, is a root whose tree's lifecycle is not yet open under the workflow, so its tree waits
// and the core's settle releases nothing. Its tree then starts running (its lifecycle opens), and the
// next settle releases it: it stands in its retro with no hold, and the implementer starts the
// retro once. The control leaves the tree waiting, and the second settle releases nothing either.
func TestAHeldRetroIsReleasedByTheFirstSettleAfterItsTreeRuns(t *testing.T) {
	t.Parallel()
	for _, runs := range []bool{true, false} {
		name := "the tree still waits"
		if runs {
			name = "the tree runs"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := stepEngine(nil)
			root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Held, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
			seedIssue(t, pool, root)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
				Branch: claim.IssueBranch(root.Key), HeadSHA: "head", Failing: []string{}})
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
			root.Hold = &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
			seedAt(t, pool, root, phase.Held)
			settle := func() {
				t.Helper()
				factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					return engine.coreEvents.Settle(ctx, tx, root.Key, "settle:"+root.Key)
				})
			}
			settle()
			if held := issueOf(t, pool, engine, root.Key); held.Phase != phase.Held || held.Hold == nil {
				t.Fatalf("%s after a settle while its tree waits stands at %s with hold %+v, want still held before its retro", root.Key, held.Phase, held.Hold)
			}
			if runs {
				seedTreeLifecycle(t, pool, root.Key)
			}
			settle()
			released := issueOf(t, pool, engine, root.Key)
			starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro)
			if !runs {
				if released.Phase != phase.Held || len(starts) != 0 {
					t.Fatalf("%s after a second settle of a waiting tree stands at %s with retro starts %+v, want held and none", root.Key, released.Phase, starts)
				}
				return
			}
			if released.Phase != phase.Retro || released.Hold != nil || len(starts) != 1 {
				t.Fatalf("%s after the settle once its tree runs stands at %s with hold %+v and retro starts %+v, want its retro, no hold and one start",
					root.Key, released.Phase, released.Hold, starts)
			}
		})
	}
}

// busyAtWaitedStart is the engine as the workflow core's adapter reaches it (workflowcore.Engine),
// but for the first start of a step that waited for its agent (StartWaitedStep): before it, busy
// makes that agent busy again, as a start of another task of the same agent can between the core's
// agent_available and the start it owes.
type busyAtWaitedStart struct {
	*Engine
	busy func(ctx context.Context, tx pgx.Tx) error
}

func (b *busyAtWaitedStart) StartWaitedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, role claim.Role,
	owed record.ObligationRef, obligationGeneration uint64,
) error {
	if busy := b.busy; busy != nil {
		b.busy = nil
		if err := busy(ctx, tx); err != nil {
			return err
		}
	}
	return b.Engine.StartWaitedStep(ctx, tx, issue, id, role, owed, obligationGeneration)
}

// startsOfTaskStep is the starts of role in key's outbox of task's step.
func startsOfTaskStep(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, task string) []record.SuperviseRequest {
	t.Helper()
	var of []record.SuperviseRequest
	for _, start := range roleStartsOf(t, pool, key, role) {
		if strings.Contains(start.Task, " Task: "+task+".") {
			of = append(of, start)
		}
	}
	return of
}

// The agent of a step turns busy between the workflow core's hand-on of it and the start it owes
// (dispatch://INFRA-6532, the owner's case): tasks x and y each have one step of the implementer
// keyed k, and y's step waits for k, which x's step holds, on the core's one wait for k. x's step
// passes, and the core's agent_available owes y's start; before that start is made, the step of
// task w, keyed k too and waiting for v's tester until then, comes to run on k. The engine's start
// finds k busy and hands the start back to the core, which withdraws the start it owed and holds y
// on one wait again: y holds one obligation, the wait's, and nothing of its step started. w's step
// leaves k, and the next fact's settle starts y's step, once: one launch, and one obligation, its
// step's.
//
// The fault it catches is a busy start that both keeps the core's owed start and opens a wait (two
// obligations, or two launches), or one that drops the start (no obligation, no launch).
func TestAnAgentBusyAgainBeforeTheCoresStartWaitsOnceAndStartsOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, logged := waitEngine()
	wrapped := &busyAtWaitedStart{Engine: engine}
	adapter := workflowcore.New(adapterStore(engine), wrapped)
	coreEventsSet.Lock()
	coreEventsOf[engine] = true
	coreEventsSet.Unlock()
	engine.UseCoreEvents(workflowcore.NewEvents(workflowcore.Runner(countedFixturePool(pool), adapter).WithClock(engine), adapter))
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "v", steps: []string{"tester"}, state: record.TaskWaiting},
		keyedTask{id: "w", steps: []string{"implementer:k"}, needs: []string{"v"}, state: record.TaskWaiting},
		keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"w", "x", "y"}, state: record.TaskWaiting})

	firstStep(t, pool, engine, root.Key)
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitAgent)
	if kinds := obligationsOf(t, pool, root.Key, "y"); !slices.Equal(kinds, []string{"start"}) {
		t.Fatalf("y's open obligations before x passes = %v, want the core's one wait for k", kinds)
	}

	wrapped.busy = func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		stored, err := engine.store.Plan(ctx, tx, root.Key, root.Generation)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf("w")
		if err := engine.store.MoveTask(ctx, tx, row.ID, stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		s, err := engine.scopeOf(ctx, tx, *issue, "w")
		if err != nil {
			return err
		}
		return engine.start(ctx, tx, s, claim.RoleImplementer, record.WaitedStart{}, taskPull{})
	}
	seedTaskPRs(t, pool, root.Key, "x")
	taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")

	if wrapped.busy != nil {
		t.Fatalf("x's pass made no start of the step that waited for k: the core owed no start after its agent_available; the engine logged:\n%s", logged)
	}
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "x", record.TaskDone, stepPlace(1))
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitAgent)
	assertNothingStarted(t, pool, root.Key, "y", stepPlace(1))
	if starts := startsOfTaskStep(t, pool, root.Key, claim.RoleImplementer, "y"); len(starts) != 0 {
		t.Fatalf("y's starts while k is busy again = %+v, want none", starts)
	}
	if kinds := obligationsOf(t, pool, root.Key, "y"); !slices.Equal(kinds, []string{"start"}) {
		t.Fatalf("y's open obligations once k is busy again = %v, want the one wait for k", kinds)
	}

	seedTaskPRs(t, pool, root.Key, "w")
	taskMoves(t, pool, engine, root.Key, "w", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitNone)
	if starts := startsOfTaskStep(t, pool, root.Key, claim.RoleImplementer, "y"); len(starts) != 1 {
		t.Fatalf("y's starts once k is free = %+v, want one launch", starts)
	}
	if kinds := obligationsOf(t, pool, root.Key, "y"); !slices.Equal(kinds, []string{"step"}) {
		t.Fatalf("y's open obligations once its step started = %v, want its step's one", kinds)
	}
}

// stepRecordsOf is each step record row of key's outbox, in queue order: "end <step>" for the end
// of a run (its payload names a result), else "start <step>".
func stepRecordsOf(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var records []string
	for _, row := range issueOutboxOf(t, pool, key, "step_record") {
		var payload struct {
			Step   int    `json:"step"`
			Result string `json:"result"`
		}
		if err := json.Unmarshal(row.payload, &payload); err != nil {
			t.Fatalf("decode step record %d of %s: %v", row.id, key, err)
		}
		what := "start"
		if payload.Result != "" {
			what = "end"
		}
		records = append(records, fmt.Sprintf("%s %d", what, payload.Step))
	}
	return records
}

// The engine's start of a step ends the issue's own runs that are over first, through the workflow
// core (settleStart, CoreEvents.SettleStart, the core's settle_start), the run of the place starting
// again among them, so that end is queued before the start: LEGION-208's run of implementing (step
// 2), which the boot opened, is open when the implementer's step starts again at step 2, and the
// outbox holds that run's end, then the new run's start. The run end is applied in the fact's own
// transaction before the start writes, so the end comes first in queue order.
//
// The fault it catches is a start that writes before the core ends the run of its place (its
// control: settleStart moved after the start's queued write), which the fact fails on: the store
// holds one open run of a place (step_starts_open_run), so no start overtakes that run's end.
func TestTheCoresEndOfTheRunOfAPlaceStartingAgainComesBeforeTheStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Implementing)
	seedAt(t, pool, root, phase.Implementing)
	bootBefore(t, pool, engine)
	if open := openRunsOf(t, pool, root.Key); !slices.Contains(open, "step:2") {
		t.Fatalf("the open runs of %s = %v, want its run of implementing (step 2)", root.Key, open)
	}
	before := len(stepRecordsOf(t, pool, root.Key))
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		s, err := engine.scopeOf(ctx, tx, *issue, "default")
		if err != nil {
			return err
		}
		return engine.start(ctx, tx, s, claim.RoleImplementer, record.WaitedStart{}, taskPull{})
	})
	if got, want := stepRecordsOf(t, pool, root.Key)[before:], []string{"end 2", "start 2"}; !slices.Equal(got, want) {
		t.Fatalf("the step records the restart of step 2 queued = %v, want %v: the end of the run of the place before its start", got, want)
	}
}
