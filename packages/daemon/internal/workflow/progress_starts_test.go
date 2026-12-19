package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-6532, two contracts of the Lean copy's engine writes on starts that Go keeps by the order of
// its writes, not by a check (ProgressProof 2026-12-19): a run starts only for a task that has
// started and does not wait for its join, and no task starts while the issue's change verifies.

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
	// Control: the witness's reading sees a join wait where one stands: x waits for its join at its first step.
	waiting := tasksOf(t, f.pool, f.engine, key)["x"]
	if waiting.State != record.TaskRunning || waiting.Place != stepPlace(1) || waiting.StepWait != record.StepWaitJoin ||
		startedUnjoined(waiting, stepPlace(1)) {
		t.Fatalf("control: x after A's pass = %s at %+v waiting %q; want it running at its first step, waiting for its join",
			waiting.State, waiting.Place, waiting.StepWait)
	}
	check("A's pass")
	rebooted(t, f.pool)
	bootBefore(t, f.pool, f.engine)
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
