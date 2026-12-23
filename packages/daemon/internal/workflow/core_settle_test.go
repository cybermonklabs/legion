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
	"github.com/sjawhar/legion/daemon/internal/core"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

func deliveredToCore(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	runner := workflowcore.Runner(corePool(pool), workflowcore.New(adapterStore(engine), engine)).WithClock(engine)
	for _, start := range superviseRowsOf(t, pool, key, "start") {
		if start.OwedEffect == 0 {
			continue
		}
		id := core.EffectID(start.OwedEffect)
		if _, err := runner.Apply(t.Context(), key, workflowcore.DeliveredKey(id),
			workflowcore.Event(key, coreworkflow.NewDelivered(workflowcore.TimeOf(engine.now()), id))); err != nil {
			t.Fatalf("tell the workflow core that the start of %s's %s owing effect %d was delivered: %v", key, start.Role, id, err)
		}
	}
}

type recordedSettles struct {
	CoreEvents
	settled []string
}

func (r *recordedSettles) Settle(_ context.Context, _ pgx.Tx, issue, _ string) error {
	r.settled = append(r.settled, issue)
	return nil
}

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
				engine.coreEvents = door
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

type busyAtWaitedStart struct {
	*Engine
	busy func(ctx context.Context, tx pgx.Tx) error
}

func (b *busyAtWaitedStart) StartWaitedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, role claim.Role,
	owed record.ObligationRef, obligationGeneration uint64, fresh bool,
) error {
	if busy := b.busy; busy != nil {
		b.busy = nil
		if err := busy(ctx, tx); err != nil {
			return err
		}
	}
	return b.Engine.StartWaitedStep(ctx, tx, issue, id, role, owed, obligationGeneration, fresh)
}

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

func TestAStartHandedBeforeTheCoresOwedStartWaitsBehindItAndStartsOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, logged := waitEngine()
	wrapped := &busyAtWaitedStart{Engine: engine}
	adapter := workflowcore.New(adapterStore(engine), wrapped)
	engine.coreEvents = workflowcore.NewEvents(workflowcore.Runner(corePool(pool), adapter).WithClock(engine), adapter)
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
		input, _ := stored.TaskOf("v")
		if err := engine.store.MoveTask(ctx, tx, input.ID, stepPlace(1), record.TaskDone); err != nil {
			return err
		}
		row, _ := stored.TaskOf("w")
		attempt, err := engine.store.StartTask(ctx, tx, row.ID, stepPlace(1), engine.now())
		if err != nil {
			return err
		}
		if attempt > 0 {
			if err := engine.store.EndJoin(ctx, tx, root.Key, root.Generation, "w", record.JoinEnd{}); err != nil {
				return err
			}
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
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitNone)
	if starts := startsOfTaskStep(t, pool, root.Key, claim.RoleImplementer, "y"); len(starts) != 1 {
		t.Fatalf("y's starts once x freed k = %+v, want the one the core owed", starts)
	}
	if kinds := obligationsOf(t, pool, root.Key, "y"); !slices.Equal(kinds, []string{"step"}) {
		t.Fatalf("y's open obligations once its step started = %v, want its step's one", kinds)
	}
	assertWaits(t, tasks, "w", stepPlace(1), record.StepWaitAgent)
	assertNothingStarted(t, pool, root.Key, "w", stepPlace(1))
	if starts := startsOfTaskStep(t, pool, root.Key, claim.RoleImplementer, "w"); len(starts) != 0 {
		t.Fatalf("w's starts while y does k = %+v, want none", starts)
	}
	if kinds := obligationsOf(t, pool, root.Key, "w"); !slices.Equal(kinds, []string{"start"}) {
		t.Fatalf("w's open obligations while y does k = %v, want the core's one wait for k", kinds)
	}

	seedTaskPRs(t, pool, root.Key, "y")
	taskMoves(t, pool, engine, root.Key, "y", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "w", stepPlace(1), record.StepWaitNone)
	if starts := startsOfTaskStep(t, pool, root.Key, claim.RoleImplementer, "w"); len(starts) != 1 {
		t.Fatalf("w's starts once y freed k = %+v, want one launch", starts)
	}
	if kinds := obligationsOf(t, pool, root.Key, "w"); !slices.Equal(kinds, []string{"step"}) {
		t.Fatalf("w's open obligations once its step started = %v, want its step's one", kinds)
	}
}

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
