package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-6532, contracts of the Lean copy's engine writes on starts and waits that Go keeps by the
// order of its writes, not by a check (ProgressProof 2026-12-19): a run starts only for a task that
// has started and does not wait for its join, a waiting task has no open run, no task starts while the
// issue's change verifies, and the merge gate's wait for attestation follows the move that ended the
// join wait.

// runStartSeen is the task of a run as the store held it in the run's insert's transaction, just
// before the insert: via names the insert (StartRun or OpenUncountedStep), place the run's place.
type runStartSeen struct {
	via   string
	task  string
	place record.TaskPlace
	held  record.PlanTask
	found bool
}

// runStartWitness is the engine's store, keeping, at each insert of a run, the run's task as the
// store holds it then (runStartSeen). The engine inserts a run at two writes alone: the start of a
// step (startStep, StartRun) and the boot's run no start of this release counted
// (OpenUncountedRuns, OpenUncountedStep).
type runStartWitness struct {
	record.Store
	seen *[]runStartSeen
}

func (s runStartWitness) witness(ctx context.Context, tx pgx.Tx, via string, task record.TaskID, place record.TaskPlace) error {
	stored, err := s.Store.Plan(ctx, tx, task.Issue(), task.Generation())
	if err != nil {
		return err
	}
	seen := runStartSeen{via: via, task: task.String(), place: place}
	if stored != nil {
		seen.held, seen.found = stored.TaskOf(task.String())
	}
	*s.seen = append(*s.seen, seen)
	return nil
}

func (s runStartWitness) StartRun(ctx context.Context, tx pgx.Tx, task record.TaskID, place record.TaskPlace, start record.RunStart) (record.Run, error) {
	if err := s.witness(ctx, tx, "StartRun", task, place); err != nil {
		return record.Run{}, err
	}
	return s.Store.StartRun(ctx, tx, task, place, start)
}

func (s runStartWitness) OpenUncountedStep(ctx context.Context, tx pgx.Tx, task record.TaskID, place record.TaskPlace, start record.RunStart) (bool, error) {
	if err := s.witness(ctx, tx, "OpenUncountedStep", task, place); err != nil {
		return false, err
	}
	return s.Store.OpenUncountedStep(ctx, tx, task, place, start)
}

// startedUnjoined says whether task, as a run's insert found it, has started at the run's place,
// running, and does not wait for its join: the Lean copy's EngineWrite.startRun witness (the task
// stands at the run's place, running) and its runStarted premise (no run's task is unstarted or
// waits for its join).
func startedUnjoined(task record.PlanTask, place record.TaskPlace) bool {
	return task.State == record.TaskRunning && task.Place == place && task.StepWait != record.StepWaitJoin
}

// Fact.lean's EngineWrite.startRun witness and the runStarted premise on runs: at every insert of a
// run, its task has started, running at the run's place, and does not wait for its join. A run is
// inserted only for a task that stands at its step and waits for nothing (standingStep,
// steps.go:112-117): the start move writes the task running at its place, and the wait for its join
// where it has needs (moveTask, line.go:532-546); the join's answer writes its heads and ends that wait
// (taskJoined, task_copy.go:116-125) before the step starts. Task a implements; x reviews and needs a.
// a passes, so x starts at its first step and waits for its join; the daemon boots again while x
// waits, and its boot opens no run of x (OpenUncountedRuns); the join ends, and x's step starts.
func TestARunsTaskHasStartedAndDoesNotWaitForItsJoin(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-x"}, needs: []string{"a"}, state: record.TaskWaiting})
	key := f.issue.Key
	// No path writes a joined head before a first join; newAttestationFixture writes one for every task.
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().SetJoinedHeads(t.Context(), tx, key, 1, "x", "", nil)
	})
	var seen []runStartSeen
	f.engine.store = runStartWitness{Store: f.engine.store, seen: &seen}
	check := func(after string) {
		t.Helper()
		for _, run := range seen {
			if !run.found || !startedUnjoined(run.held, run.place) {
				t.Errorf("after %s, %s inserted a run of task %s at %+v while the task (found %t) stood %s at %+v waiting %q; want it running at the run's place, not waiting for its join",
					after, run.via, run.task, run.place, run.found, run.held.State, run.held.Place, run.held.StepWait)
			}
		}
	}

	mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
	// Control: the witness's reading sees a join wait where one stands: x waits for its join at its first
	// step. It is read, and the daemon's boot pass runs (Engine.OpenUncountedRuns), on transactions of
	// their own (factTx), with none of the test helpers' boot passes before them.
	var waiting record.PlanTask
	factTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := f.engine.store.Plan(ctx, tx, key, 1)
		if err == nil && stored != nil {
			waiting, _ = stored.TaskOf("x")
		}
		return err
	})
	if waiting.State != record.TaskRunning || waiting.Place != stepPlace(1) || waiting.StepWait != record.StepWaitJoin ||
		startedUnjoined(waiting, stepPlace(1)) {
		t.Fatalf("control: x after A's pass = %s at %+v waiting %q; want it running at its first step, waiting for its join",
			waiting.State, waiting.Place, waiting.StepWait)
	}
	check("A's pass")
	factTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		opened, err := f.engine.OpenUncountedRuns(ctx, tx)
		t.Logf("the boot while x waits for its join opened %d runs", opened)
		return err
	})
	check("a boot while x waits for its join")
	if t.Failed() {
		return
	}

	joinEnds(t, f.pool, f.engine, key, "x")
	check("x's join")
	if !sawRunOf(seen, "x", stepPlace(1)) {
		t.Fatalf("UNKNOWN: the witness saw no run of x at its first step after its join (it saw %+v); want x's step started", seen)
	}
}

// sawRunOf says whether seen holds an insert of a run of task at place.
func sawRunOf(seen []runStartSeen, task string, place record.TaskPlace) bool {
	for _, run := range seen {
		if run.task == task && run.place == place {
			return true
		}
	}
	return false
}

// runsOfTask is the runs of task of key as the store holds them: the open ones (record.Store.OpenRuns,
// step_starts.go:692-701, run = 'open') and how many rows of any mark it holds (step_starts).
func runsOfTask(t *testing.T, pool *pgxpool.Pool, key, task string) (open []record.Run, rows int) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		runs, err := record.NewStore().OpenRuns(t.Context(), tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Ref.Task().String() == task {
				open = append(open, run)
			}
		}
		return tx.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and task = $2`, key, task).Scan(&rows)
	})
	return open, rows
}

// The open-run form of Fact.lean's replan and runStarted premises on runs (ProgressProof's reading of
// C8, 2026-12-19): a task waiting at no act, which the Lean copy reads as unstarted, has no open run. A
// run opens only at a start, and every road back to waiting at no act comes from a stop, which ends
// the run of the step it stops in its own transaction (stopTask's endStopped, plan_stop.go:74-79,
// 147); a run a stop left open would still end at the next settle, since a task at no act stands at
// no step (the core's runOver, core/workflow/settle.go:190-193). Task b implements and x tests, each
// running at its first step, so the scenario's boot opens a run of each. The owner stops x; version 2
// changes x to need b, which is not done, so the version ends x's stop into a wait at no act
// (startAtFirstStep, waitAtNoAct, plan_stop.go:589-604). x then has no open run, and the ended row of
// its run stays. The control: b, running, holds its open run.
func TestAWaitingTaskHasNoOpenRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"tester:x"}, agents: []claim.Agent{"test-x"}, state: record.TaskRunning, place: stepPlace(1)})
	seedTaskBranch(t, pool, root.Key, "b", "legion/"+root.Key)
	seedTaskBranch(t, pool, root.Key, "x", "legion/"+root.Key+".x")
	bootBefore(t, pool, engine)
	if open, _ := runsOfTask(t, pool, root.Key, "x"); len(open) != 1 {
		t.Fatalf("setup: x running at its first step has the open runs %+v; want the one the boot opened", open)
	}
	apply := applyFacts(t, pool, engine)
	if result := apply("stop-x", ownersStop(t, root, "x")); result.Refusal != nil {
		t.Fatalf("the owner's stop of x was refused: %+v", result.Refusal)
	}
	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		roleBlock("b", "implementer", ""), roleBlock("x", "tester", " Again.", "b"))))
	x := tasksOf(t, pool, engine, root.Key)["x"]
	if x.State != record.TaskWaiting || x.Place.Started() {
		t.Fatalf("setup: x after version 2 = %s at %+v; want it waiting at no act for b", x.State, x.Place)
	}
	open, rows := runsOfTask(t, pool, root.Key, "x")
	if len(open) != 0 {
		t.Errorf("x, waiting at no act, has the open runs %+v; want none: a stop ends the run of the step it stops", open)
	}
	if rows == 0 {
		t.Errorf("UNKNOWN: the store holds no run row of x; want the ended row of the run the boot opened")
	}
	// Control: the reading sees an open run where one stands: b runs its first step.
	if open, _ := runsOfTask(t, pool, root.Key, "b"); len(open) != 1 {
		t.Errorf("control: b, running at its first step, has the open runs %+v; want one", open)
	}
}

// attestationWaitSeen is a task as the store held it in the transaction of a write of its step's wait
// for its attestation, just before the write.
type attestationWaitSeen struct {
	task  string
	held  record.PlanTask
	found bool
}

// attestationWaitWitness is the engine's store, keeping, at each write of a step's wait for its
// attestation (record.Store.SetStepWait with record.StepWaitAttestation), the task as the store holds
// it then (attestationWaitSeen): the merge gate writes it so (waitAttestation, from transition at
// engine_transition.go:164-171).
type attestationWaitWitness struct {
	record.Store
	seen *[]attestationWaitSeen
}

func (s attestationWaitWitness) SetStepWait(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, wait record.StepWait, at *time.Time) error {
	if wait == record.StepWaitAttestation {
		stored, err := s.Store.Plan(ctx, tx, issue, generation)
		if err != nil {
			return err
		}
		seen := attestationWaitSeen{task: task}
		if stored != nil {
			seen.held, seen.found = stored.TaskOf(task)
		}
		*s.seen = append(*s.seen, seen)
	}
	return s.Store.SetStepWait(ctx, tx, issue, generation, task, wait, at)
}

// Fact.lean's waitAttest premise (ProgressProof's premise list, row B25d): the wait for attestation is
// never written over a wait for the join. The merge gate writes it (waitAttestation) only in the
// transition of a task's pass of its last step (engine_transition.go:164-171), and a task's step runs
// only once the join's answer ended its join wait (taskJoined, task_copy.go:116-125), so the step
// before the gate stood with no join wait, its join landed. Task a implements; m implements, needs a
// and merges. a passes, so m starts at its first step and waits for its join; the join ends, m's step
// starts, and m passes it. Its gate is shut, since no read of m's head has answered yet, so m waits
// for its attestation. At each write of that wait m waited for no join, and held the inputs its join
// wrote. The control: the witness's reading sees a join wait where one stands: a write of m's wait
// for attestation made while m waits for its join, after a's pass, is read as one over a join wait.
func TestTheMergeGateWaitFollowsTheMoveThatEndedTheWait(t *testing.T) {
	t.Parallel()
	// gate is the fixture with the witness in place: a, implementing, and m, which needs a and merges,
	// with no joined head before its first join (newAttestationFixture writes one for every task).
	gate := func(t *testing.T) (*attestationFixture, *[]attestationWaitSeen) {
		t.Helper()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "m", steps: []string{"implementer"}, agents: []claim.Agent{"impl-m"}, needs: []string{"a"}, state: record.TaskWaiting})
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			return record.NewStore().SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "m", "", nil)
		})
		seen := &[]attestationWaitSeen{}
		f.engine.store = attestationWaitWitness{Store: f.engine.store, seen: seen}
		return f, seen
	}
	t.Run("the gate's wait", func(t *testing.T) {
		t.Parallel()
		f, seen := gate(t)
		key := f.issue.Key
		check := func(after string) {
			t.Helper()
			for _, write := range *seen {
				if !write.found || write.held.StepWait == record.StepWaitJoin || len(write.held.JoinedInputs) == 0 {
					t.Errorf("after %s, the wait for attestation of task %s was written while the task (found %t) stood %s at %+v waiting %q with joined inputs %v; want it waiting for no join, its join landed",
						after, write.task, write.found, write.held.State, write.held.Place, write.held.StepWait, write.held.JoinedInputs)
				}
			}
		}
		mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
		check("A's pass")
		if t.Failed() {
			return
		}
		if m := tasksOf(t, f.pool, f.engine, key)["m"]; m.State != record.TaskRunning || m.Place != stepPlace(1) || m.StepWait != record.StepWaitJoin {
			t.Fatalf("setup: m after A's pass = %s at %+v waiting %q; want it running at its first step, waiting for its join", m.State, m.Place, m.StepWait)
		}
		joinEnds(t, f.pool, f.engine, key, "m")
		check("m's join")
		mustTake(t, "M's implementation", f.complete("m", claim.RoleImplementer, "impl-m", "", "m-report"))
		check("m's pass")
		gated := tasksOf(t, f.pool, f.engine, key)["m"]
		written := 0
		for _, write := range *seen {
			if write.task == "m" {
				written++
			}
		}
		if gated.StepWait != record.StepWaitAttestation || written == 0 {
			t.Fatalf("UNKNOWN: m after its pass = %s at %+v waiting %q, with %d writes of its attestation wait seen; want it waiting for attestation at its merge's gate, the wait written",
				gated.State, gated.Place, gated.StepWait, written)
		}
	})
	t.Run("control: the witness reads a join wait", func(t *testing.T) {
		t.Parallel()
		f, seen := gate(t)
		mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			since := stepClock
			return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "m", record.StepWaitAttestation, &since)
		})
		overJoin := false
		for _, write := range *seen {
			overJoin = overJoin || write.task == "m" && write.found && write.held.StepWait == record.StepWaitJoin
		}
		if !overJoin {
			t.Errorf("control: the writes of m's wait for attestation read %+v; want one read over m's wait for its join", *seen)
		}
	})
}

// readyChild stands waitRig's child at at with the owner's plan of two tasks: a (implementer,
// reviewer), done at its review, and x (implementer), which needs a and waits at no act, so its
// needs are done. At verifying the child stands where GitHub's merge left it (mergeChild), its
// close waiting on its checks; at admitted its tree's gate is open.
func readyChild(t *testing.T, at phase.Phase) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	if at == phase.Verifying {
		rig.seedChild(waitChild, phase.Merging, "retro")
	} else {
		rig.seedChild(waitChild, at, "todo")
	}
	approvedGate(t, rig, waitChild)
	if at == phase.Verifying {
		rig.mergeChild()
	}
	if child := rig.issue(waitChild); child.Phase != at {
		t.Fatalf("setup: %s stands in %s, want %s", waitChild, child.Phase, at)
	}
	v := record.PlanVersion{Issue: waitChild, Generation: waitGeneration, Version: 1, ArtifactID: planArtifact, Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, waitRoot, claim.RoleArchitect)), GivenAt: rig.now}
	tasks := []record.PlanTask{
		{Issue: waitChild, Generation: waitGeneration, Task: "a", PlanVersion: 1, BlockText: "Fix the widget.", State: record.TaskDone,
			Place: stepPlace(2)},
		{Issue: waitChild, Generation: waitGeneration, Task: "x", PlanVersion: 1, BlockText: "Do x.", Needs: []string{"a"}, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: waitChild, Generation: waitGeneration, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: waitChild, Generation: waitGeneration, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
		{Issue: waitChild, Generation: waitGeneration, Task: "x", Position: 1, Role: "implementer", Type: "implementation"},
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		if err := record.NewStore().DeletePlan(t.Context(), tx, waitChild, waitGeneration); err != nil {
			return err
		}
		return record.NewStore().PutPlan(t.Context(), tx, v, tasks, steps)
	})
	return rig
}

// xStarts is how far x of the rig's child went toward a start: where it stands, the worker starts
// queued for it and the joins of its needs queued (task_branch rows).
type xStarts struct {
	task   record.PlanTask
	starts int
	joins  int
}

func xStartsOf(t *testing.T, rig *waitRig) xStarts {
	t.Helper()
	got := xStarts{task: tasksOf(t, rig.pool, rig.engine, waitChild)["x"]}
	for _, start := range superviseRowsOf(t, rig.pool, waitChild, "start") {
		if start.PlanTask == "x" {
			got.starts++
		}
	}
	for _, row := range joinRowsOf(t, rig.pool, waitChild) {
		if row == "x at 3" {
			got.joins++
		}
	}
	return got
}

// unstarted says whether x stands as a task that never started: waiting at no act, with no start
// and no join of it queued.
func (x xStarts) unstarted() bool {
	return x.task.State == record.TaskWaiting && !x.task.Place.Started() && x.starts == 0 && x.joins == 0
}

// Fact.lean's EngineWrite.engineMove premise on a start (VersionRules.verifying s = false) and
// EngineWrite.readyJoin: while an issue's change verifies, no task starts and no join is asked.
// startReady and the move it makes (moveTask, waitForJoin) read no phase; the protection is that no
// caller of startReady runs in verifying. This test holds the phase start's caller: the gate's
// opening returns out of admitted before it starts anything (gateOpened, engine_phase_start.go:438).
// The child stands in verifying after its merge with x waiting, its needs done; its phase start
// (StartFirstPhase) leaves x waiting at no act, with no start and no join queued. The control: the
// same plan with the child at admitted, whose phase start starts x at its first step and asks its
// join.
func TestNoStartWhileTheChangeVerifies(t *testing.T) {
	t.Parallel()
	t.Run("the phase start", func(t *testing.T) {
		t.Parallel()
		rig := readyChild(t, phase.Verifying)
		if before := xStartsOf(t, rig); !before.unstarted() {
			t.Fatalf("setup: x = %s at %+v with %d starts and %d joins; want it waiting at no act, nothing queued",
				before.task.State, before.task.Place, before.starts, before.joins)
		}
		firstStepRaw(t, rig.pool, rig.engine, waitChild)
		if got := xStartsOf(t, rig); !got.unstarted() {
			t.Errorf("after the phase start in verifying, x = %s at %+v waiting %q with %d starts and %d joins; want it waiting at no act, with no start and no join: no task starts while the change verifies",
				got.task.State, got.task.Place, got.task.StepWait, got.starts, got.joins)
		}
	})
	t.Run("control: at work the phase start starts x", func(t *testing.T) {
		t.Parallel()
		rig := readyChild(t, phase.Admitted)
		firstStepRaw(t, rig.pool, rig.engine, waitChild)
		got := xStartsOf(t, rig)
		if got.task.State != record.TaskRunning || got.task.Place != stepPlace(1) || got.task.StepWait != record.StepWaitJoin || got.joins != 1 {
			t.Errorf("control: after the phase start at admitted, x = %s at %+v waiting %q with %d joins; want it running at its first step, its join asked",
				got.task.State, got.task.Place, got.task.StepWait, got.joins)
		}
	})
}
