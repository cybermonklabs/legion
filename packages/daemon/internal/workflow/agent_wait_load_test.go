package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// loadCoreState is the state the workflow core's adapter over engine loads for key in tx, for a
// settle at the runner's time, with what the runner keeps of key.
func loadCoreState(ctx context.Context, tx pgx.Tx, engine *Engine, key string) (coreworkflow.State, error) {
	var kept corerun.Kept[coreworkflow.Effect]
	err := tx.QueryRow(ctx, `select now, minted from core_subjects where core = $1 and subject = $2`, workflowcore.Name, key).
		Scan(&kept.Now, &kept.Minted)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return coreworkflow.State{}, fmt.Errorf("read what the runner keeps of %s: %w", key, err)
	}
	rows, err := tx.Query(ctx, `select effect from core_effects where core = $1 and subject = $2 order by id`, workflowcore.Name, key)
	if err != nil {
		return coreworkflow.State{}, fmt.Errorf("read the effects the runner keeps of %s: %w", key, err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return coreworkflow.State{}, err
	}
	for _, body := range bodies {
		var f composed.WorkflowEffect
		if err := json.Unmarshal(body, &f); err != nil {
			return coreworkflow.State{}, err
		}
		if f.Part == composed.PartWorkflow {
			kept.Effects = append(kept.Effects, f.Workflow)
		}
	}
	at := max(kept.Now, core.Time(engine.Now().UnixMilli()))
	return workflowcore.New(adapterStore(engine), engine).Load(ctx, tx, key, coreworkflow.NewSettle(at), kept)
}

// committedCoreState is loadCoreState in a transaction of its own, of what the facts committed.
func committedCoreState(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) coreworkflow.State {
	t.Helper()
	var s coreworkflow.State
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		s, err = loadCoreState(t.Context(), tx, engine, key)
		return err
	})
	return s
}

// keptWorkflowEffect is the workflow effect of id that the runner keeps of key, and whether it keeps one.
func keptWorkflowEffect(t *testing.T, pool *pgxpool.Pool, key string, id core.EffectID) (coreworkflow.Effect, bool) {
	t.Helper()
	var body []byte
	err := pool.QueryRow(t.Context(), `select effect from core_effects where core = $1 and subject = $2 and id = $3`,
		workflowcore.Name, key, id).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return coreworkflow.Effect{}, false
	}
	if err != nil {
		t.Fatalf("read the kept effect %d of %s: %v", id, key, err)
	}
	var f composed.WorkflowEffect
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatalf("decode the kept effect %d of %s: %v", id, key, err)
	}
	return f.Workflow, f.Part == composed.PartWorkflow
}

// The running agents the loader gives are in byte order of their tasks, the order the core's copy
// keeps them in and searches them by: tasks ab and a-c, each an implementer of an agent of its own,
// and z, which needs both, start at the first step, and the state loaded then lists a-c's occupant
// before ab's. The test server's collation puts ab before a-c (the control: a read in the
// collation's order lists ab first there).
//
// The fault it catches is the running steps read in the database's collation (its control:
// RunningColumn ordered by t.task alone).
func TestTheLoadedRunningAgentsStandInByteOrder(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var collationFirst bool
	if err := pool.QueryRow(t.Context(), `select 'ab' < 'a-c'`).Scan(&collationFirst); err != nil {
		t.Fatal(err)
	}
	if !collationFirst {
		t.Fatal("this server's collation puts a-c before ab, as bytes do, so a read in the collation's order passes here; run it on a server whose collation is en_US.utf8")
	}
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	mustTake(t, "version 1", applyFacts(t, pool, engine)("plan-1", laterVersion(t, root.Key, root.Generation, 1,
		plan.Task{ID: "ab", Text: "Do ab.", Steps: []plan.Step{{Role: "implementer", Key: "k1"}}},
		plan.Task{ID: "a-c", Text: "Do a-c.", Steps: []plan.Step{{Role: "implementer", Key: "k2"}}},
		plan.Task{ID: "z", Text: "Do z.", Needs: []string{"ab", "a-c"}, Steps: []plan.Step{{Role: "tester"}}})))
	firstStep(t, pool, engine, root.Key)

	var occupants []string
	for _, o := range committedCoreState(t, pool, engine, root.Key).RunningAgents {
		occupants = append(occupants, o.Task)
	}
	if want := []string{"a-c", "ab"}; !slices.Equal(occupants, want) {
		t.Fatalf("the loaded occupants are %v, want %v: both start at the first step, in byte order", occupants, want)
	}
}

// A held start whose step stopped waiting names the claim and the phase it was held under: m runs
// its review of agent k, and w, `implementer reviewer:k`, passes its implementation, so its review
// waits for k on the core's wait. The owner's move of w back to its first step writes w there
// (record.Store.MoveTask), which ends the wait on w's row while its start obligation stays open
// until the core's next agent_available. The state loaded then, which the move's settle reads,
// holds w's held start at its review with the claim and the phase the core held it under.
//
// The fault it catches is a held start rebuilt from its obligation alone (its control: the loader's
// waiter of an open obligation whose step no longer waits, with no claim and no phase).
func TestAHeldStartWhoseStepMovedNamesTheClaimItWasHeldUnder(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "m", steps: []string{"implementer:m", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(2)},
		keyedTask{id: "w", steps: []string{"implementer:w", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"m", "w"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error { return engine.store.DeletePullRequest(t.Context(), tx, root.Repo, 42) })
	seedTaskPRs(t, pool, root.Key, "m", "w")
	taskMoves(t, pool, engine, root.Key, "w", TriggerImplementationReady, "")
	heldOf := func(s coreworkflow.State) (coreworkflow.AgentWaiter, bool) {
		i := slices.IndexFunc(s.AgentWaiters, func(a coreworkflow.AgentWaiter) bool { return a.Task == "w" && a.Place == 2 })
		if i < 0 {
			return coreworkflow.AgentWaiter{}, false
		}
		return s.AgentWaiters[i], true
	}
	waiting := committedCoreState(t, pool, engine, root.Key)
	held, ok := heldOf(waiting)
	if !ok || held.Episode == 0 || held.Claim == "" {
		t.Fatalf("w after its implementation holds %+v among %+v, want the core's held start of its review", held, waiting.AgentWaiters)
	}

	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := engine.store.MoveTask(t.Context(), tx, storedTaskID(t, tx, engine.store, root.Key, root.Generation, "w"), stepPlace(1), record.TaskRunning); err != nil {
		t.Fatal(err)
	}
	moved, err := loadCoreState(t.Context(), tx, engine, root.Key)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(moved.Tasks, func(task coreworkflow.Task) bool { return task.ID == "w" && task.At == 1 && task.Wait == "" }) {
		t.Fatalf("w after the move = %+v, want it at its first step waiting for nothing: the case is not reached", moved.Tasks)
	}
	got, ok := heldOf(moved)
	if !ok {
		t.Fatalf("the state after the move holds no held start of w at its review among %+v, want the one its open obligation keeps", moved.AgentWaiters)
	}
	if got.Claim != held.Claim || got.Start.Claim != held.Claim || got.Start.Phase != held.Start.Phase {
		t.Fatalf("w's held start after the move names claim %q (start %q, phase %q), want claim %q and phase %q as the core held it",
			got.Claim, got.Start.Claim, got.Start.Phase, held.Claim, held.Start.Phase)
	}
}

// A load refuses a held start whose episode is above the last effect id the runner minted: w's
// review waits for k on the core's wait while m runs its review of k, as in
// TestAHeldStartWhoseStepMovedNamesTheClaimItWasHeldUnder. An episode is the id of the await_agent
// that opened the wait, and the runner mints every effect id above those it minted
// (core_subjects.minted, corerun's mintedInOrder), so a stored episode is at most minted. The core's
// queue of held starts reads it (the Lean copy's HeldStartsKept): a new wait's id then rises above
// every stored one, so the queue never takes a stored wait for the new one and drops it.
//
// The planted fault lowers the runner's minted below w's episode, and the load must refuse the
// state, naming that episode. The control is the same load without the fault, which gives w's held
// start.
func TestALoadRefusesAHeldStartAboveTheLastMintedId(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "m", steps: []string{"implementer:m", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(2)},
		keyedTask{id: "w", steps: []string{"implementer:w", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"m", "w"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error { return engine.store.DeletePullRequest(t.Context(), tx, root.Repo, 42) })
	seedTaskPRs(t, pool, root.Key, "m", "w")
	taskMoves(t, pool, engine, root.Key, "w", TriggerImplementationReady, "")
	waiting := committedCoreState(t, pool, engine, root.Key)
	i := slices.IndexFunc(waiting.AgentWaiters, func(a coreworkflow.AgentWaiter) bool { return a.Task == "w" && a.Place == 2 })
	if i < 0 || waiting.AgentWaiters[i].Episode == 0 {
		t.Fatalf("w after its implementation holds no held start of its review among %+v: the case is not reached", waiting.AgentWaiters)
	}
	episode := waiting.AgentWaiters[i].Episode
	if episode > waiting.LastEffect {
		t.Fatalf("the control's state holds episode %d above the last minted id %d", episode, waiting.LastEffect)
	}

	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `update core_subjects set minted = $3 where core = $1 and subject = $2`,
		workflowcore.Name, root.Key, int64(episode)-1); err != nil {
		t.Fatal(err)
	}
	_, err = loadCoreState(t.Context(), tx, engine, root.Key)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("holds episode %d, above the last effect id minted, %d", episode, episode-1)) {
		t.Fatalf("the load with the runner's minted at %d, below w's episode %d, answered %v; want its refusal naming the episode", episode-1, episode, err)
	}
}

// The loader gives no wait for an agent that the core does not own: x runs its step of agent k, and
// y's step waits for k on a row an earlier release wrote, with no mark of a start obligation of the
// core's (plan_tasks.agent_wait_effect 0). The state loaded holds no held start of episode 0.
//
// The fault it catches is a loader that gives such a row as a held start of no episode (its
// control: the waiter of a row whose mark names no open obligation, given with episode 0).
func TestTheLoaderGivesNoHeldStartOfEpisodeZero(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.SetStepWait(t.Context(), tx, root.Key, root.Generation, "y", record.StepWaitAgent, &stepClock)
	})
	var mark int64
	if err := pool.QueryRow(t.Context(), `select agent_wait_effect from plan_tasks where issue = $1 and generation = $2 and task = 'y' and step_wait = 'agent'`,
		root.Key, int64(root.Generation)).Scan(&mark); err != nil || mark != 0 {
		t.Fatalf("y's row reads mark %d (%v), want a wait for its agent with mark 0: the case is not seeded", mark, err)
	}
	for _, w := range committedCoreState(t, pool, engine, root.Key).AgentWaiters {
		if w.Episode == 0 {
			t.Fatalf("the loaded state holds the held start %+v of episode 0, a wait the core does not own", w)
		}
	}
}
