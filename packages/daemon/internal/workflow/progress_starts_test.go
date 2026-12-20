package workflow

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-6532, contracts of the Lean copy's engine writes on starts and waits that Go keeps by the
// order of its writes, not by a check, and the progress proof assumes: a run starts only for a task that
// has started and does not wait for its join, a waiting task has no open run of a step, no task starts at
// the phase start while the issue's change verifies, and the merge gate's wait for attestation follows
// the move that ended the join wait.

// heldTask is task of the plan of issue at generation as records holds it in tx, and whether the
// plan holds it.
func heldTask(ctx context.Context, tx pgx.Tx, records record.Store, issue string, generation uint64, task string) (record.PlanTask, bool, error) {
	stored, err := records.Plan(ctx, tx, issue, generation)
	if err != nil || stored == nil {
		return record.PlanTask{}, false, err
	}
	held, found := stored.TaskOf(task)
	return held, found, nil
}

// clearJoinedHead writes task's joined head and inputs empty: no path writes a joined head before a
// task's first join, and newAttestationFixture writes one for every task.
func (f *attestationFixture) clearJoinedHead(task string) {
	f.t.Helper()
	seedRecord(f.t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().SetJoinedHeads(f.t.Context(), tx, f.issue.Key, f.issue.Generation, task, "", nil)
	})
}

// witness makes store e's, and builds e's door to the core again over it: e built the door over the
// store it had (New, testCore), so the core's own writes go through store too.
func witness(e *Engine, store record.Store) {
	e.store = store
	e.coreEvents = testCore(store, e)
}

// witnessed makes store the fixture engine's (witness).
func (f *attestationFixture) witnessed(store record.Store) { witness(f.engine, store) }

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
	held, found, err := heldTask(ctx, tx, s.Store, task.Issue(), task.Generation(), task.String())
	if err != nil {
		return err
	}
	*s.seen = append(*s.seen, runStartSeen{via: via, task: task.String(), place: place, held: held, found: found})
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
// running, and waits for nothing, its join among them.
func startedUnjoined(task record.PlanTask, place record.TaskPlace) bool {
	return task.State == record.TaskRunning && task.Place == place && task.StepWait == record.StepWaitNone
}

// joinLanded says whether task, as a run's insert found it, holds what the answer of its join writes:
// a task with needs holds its joined head (taskJoined's SetJoinedHeads, task_copy.go:116, in a plan
// that attests). The start clears the step's wait just before it inserts the run (startWith,
// effects_starts.go:156-164), so the wait the insert reads cannot show a step started before its join
// was answered; the joined head can.
func joinLanded(task record.PlanTask) bool {
	return len(task.Needs) == 0 || task.JoinedHead != ""
}

// INFRA-6532, the step's part of the progress proof's premise on a run's start (Fact.lean's
// EngineWrite.startRun): at every insert of a run at a step place, its task has started, running at
// that step, waits for nothing, and, where it has needs, holds the head its join's answer wrote. The
// test holds the place, the wait and the join; it drives no run at a merge place and reads none of the
// premise's terms on a merge. A run at a step is inserted only for a task that stands at its step and
// waits for nothing (standingStep, steps.go:112-117): the start move writes the task running at its
// place, and the wait for its join where it has needs (moveTask, line.go:532-546); the join's answer
// writes its heads and ends that wait (taskJoined, task_copy.go:116-125) before the step starts. The
// witness reads every insert through the engine's store: the engine's own, its core door's and the
// completion route's.
//
// Go also inserts runs away from their task's step, which this test leaves out and
// TestRunsThatStartAwayFromTheirTasksStep pins as today's behaviour:
//   - the retro beside the merge: the move into merging (startMove, engine_phase_start.go:180-181)
//     gives the retro (giveRetroBesideMerge, retro.go:428-452), whose start (openRetroOn's startStep,
//     retro.go:300) inserts a run at the retro place while the task stands at its merge;
//   - the retro after a close: the close (linger.go:169, 202, 401) opens it (openRetroAfterClose,
//     retro.go:248-268), whose start (retro.go:300) inserts a run at the retro place of a task whose
//     issue has left the workflow;
//   - a relaunch on another role profile (splitAtProfile, steps.go:1027-1029, and startAgainAt,
//     steps.go:1047-1066), which starts a run again at the open run's own place with no standingStep,
//     so a relaunch of a retro starts a run at the retro place.
//
// Task a implements; x reviews and needs a. a passes, so x starts at its first step and waits for its
// join, with no run of x; the daemon boots again while x waits, and its boot opens no run of x
// (OpenUncountedRuns); the join ends, and x's step starts. The control of the boot: with x's wait for
// its join cleared, the same boot opens x's run, so the boot reads x and leaves it for its wait alone.
func TestARunsTaskHasStartedAndDoesNotWaitForItsJoin(t *testing.T) {
	t.Parallel()
	// passed passes a, x waiting for its join at its first step, with the witness in place.
	passed := func(t *testing.T) (*attestationFixture, *[]runStartSeen) {
		t.Helper()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "x", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-x"}, needs: []string{"a"}, state: record.TaskWaiting})
		f.clearJoinedHead("x")
		seen := &[]runStartSeen{}
		f.witnessed(runStartWitness{Store: f.engine.store, seen: seen})
		mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
		// The witness's reading sees a join wait where one stands: x waits for its join at its first step.
		var waiting record.PlanTask
		var found bool
		seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
			waiting, found, err = heldTask(t.Context(), tx, f.engine.store, f.issue.Key, f.issue.Generation, "x")
			return err
		})
		if !found || waiting.State != record.TaskRunning || waiting.Place != stepPlace(1) || waiting.StepWait != record.StepWaitJoin ||
			startedUnjoined(waiting, stepPlace(1)) {
			t.Fatalf("setup: x after A's pass (held by the plan: %t) = %s at %+v waiting %q; want it running at its first step, waiting for its join",
				found, waiting.State, waiting.Place, waiting.StepWait)
		}
		return f, seen
	}
	// boot runs the daemon's boot pass (Engine.OpenUncountedRuns) on a transaction of its own, with none
	// of the test helpers' boot passes before it.
	boot := func(t *testing.T, f *attestationFixture) {
		t.Helper()
		factTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			opened, err := f.engine.OpenUncountedRuns(ctx, tx)
			t.Logf("the boot opened %d runs", opened)
			return err
		})
	}
	t.Run("the starts", func(t *testing.T) {
		t.Parallel()
		f, seen := passed(t)
		check := func(after string) {
			t.Helper()
			for _, run := range *seen {
				if run.place.Kind != record.PlaceStep {
					continue
				}
				if !run.found || !startedUnjoined(run.held, run.place) || !joinLanded(run.held) {
					t.Errorf("after %s, %s inserted a run of task %s at %+v while the task (found %t) stood %s at %+v waiting %q with joined head %q; want it running at the run's step, waiting for nothing, its join answered",
						after, run.via, run.task, run.place, run.found, run.held.State, run.held.Place, run.held.StepWait, run.held.JoinedHead)
				}
			}
		}
		check("A's pass")
		if _, rows := runsOfTask(t, f.pool, f.issue.Key, f.issue.Generation, "x"); rows != 0 {
			t.Errorf("after A's pass, the store holds %d runs of x; want none: x's step starts only once its join is answered", rows)
		}
		boot(t, f)
		check("a boot while x waits for its join")
		if _, rows := runsOfTask(t, f.pool, f.issue.Key, f.issue.Generation, "x"); rows != 0 {
			t.Errorf("after a boot while x waits for its join, the store holds %d runs of x; want none", rows)
		}
		if t.Failed() {
			return
		}
		joinEnds(t, f.pool, f.engine, f.issue.Key, "x")
		check("x's join")
		if !slices.ContainsFunc(*seen, func(run runStartSeen) bool { return run.task == "x" && run.place == stepPlace(1) }) {
			t.Fatalf("UNKNOWN: the witness saw no run of x at its first step after its join (it saw %+v); want x's step started", *seen)
		}
	})
	t.Run("control: the boot opens x's run once x waits for nothing", func(t *testing.T) {
		t.Parallel()
		f, seen := passed(t)
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			return record.NewStore().SetStepWait(t.Context(), tx, f.issue.Key, f.issue.Generation, "x", record.StepWaitNone, nil)
		})
		boot(t, f)
		if !slices.ContainsFunc(*seen, func(run runStartSeen) bool {
			return run.via == "OpenUncountedStep" && run.task == "x" && run.place == stepPlace(1) && run.found && startedUnjoined(run.held, run.place)
		}) {
			t.Errorf("control: the boot with x at its first step waiting for nothing inserted %+v; want OpenUncountedStep of x at its first step", *seen)
		}
	})
}

// retroAwayFrom fails the test unless seen holds an insert of a run of task at its retro place while
// the task did not stand there running and waiting for nothing, and logs the first one.
func retroAwayFrom(t *testing.T, seen []runStartSeen, task, what string) {
	t.Helper()
	for _, run := range seen {
		if run.task == task && run.place.Kind == record.PlaceRetro && !(run.found && startedUnjoined(run.held, run.place)) {
			t.Logf("%s: %s inserted a run of task %s at %+v while the task (found %t) stood %s at %+v waiting %q",
				what, run.via, run.task, run.place, run.found, run.held.State, run.held.Place, run.held.StepWait)
			return
		}
	}
	t.Errorf("%s: the witness saw no run of task %s inserted at its retro place away from where the task stands (it saw %+v); want today's start there",
		what, task, seen)
}

// Today's behaviour, held for INFRA-6532 beside TestARunsTaskHasStartedAndDoesNotWaitForItsJoin, which
// holds the runs at a step: Go inserts a run where its task does not stand, at three starts that
// test's comment names with their lines. Each case drives its start through its own path with the
// run-start witness in place, and requires an insert at the task's retro place while the task stood
// elsewhere: the retro beside the merge at the owner's sign-off into merging; the retro after a close
// at a person's done of a member that implements; and a relaunch of that retro (startAgainAt, as
// splitAtProfile calls it). These starts feed the progress proof's premises on a retro's start and on
// its restart, not its premise on a step's. A change of Go that starts these runs at the task's step,
// or not at all, changes this test, and those premises with it.
func TestRunsThatStartAwayFromTheirTasksStep(t *testing.T) {
	t.Parallel()
	t.Run("the retro beside the merge", func(t *testing.T) {
		t.Parallel()
		r := newRetroRig(t)
		r.root(t, phase.Admitted)
		r.runTo(t, "LEGION-208", phase.Accepting)
		task := walkOf(t, r.pool, r.engine, "LEGION-208").Task
		var seen []runStartSeen
		witness(r.engine, runStartWitness{Store: r.engine.store, seen: &seen})
		if result := signsOff(t, r.pool, r.engine, "LEGION-208"); result.Refusal != nil {
			t.Fatalf("the sign-off was refused: %+v", result.Refusal)
		}
		retroAwayFrom(t, seen, task, "the sign-off into merging")
	})
	// closed closes LEGION-209, a member in implementing, with the witness in place, and answers its
	// rig, its task and the witness's inserts.
	closed := func(t *testing.T) (*retroRig, string, *[]runStartSeen) {
		t.Helper()
		r := newRetroRig(t)
		r.root(t, phase.Implementing)
		r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
		r.runTo(t, "LEGION-209", phase.Implementing)
		task := walkOf(t, r.pool, r.engine, "LEGION-209").Task
		seen := &[]runStartSeen{}
		witness(r.engine, runStartWitness{Store: r.engine.store, seen: seen})
		r.person(t, "LEGION-209", "done")
		return r, task, seen
	}
	t.Run("the retro after a close", func(t *testing.T) {
		t.Parallel()
		_, task, seen := closed(t)
		retroAwayFrom(t, *seen, task, "the close")
	})
	t.Run("a relaunch of the retro after a close", func(t *testing.T) {
		t.Parallel()
		r, task, seen := closed(t)
		before := len(*seen)
		relaunched := false
		factTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := r.engine.store.Issue(ctx, tx, "LEGION-209")
			if err != nil || issue == nil {
				return fmt.Errorf("read LEGION-209: %v", err)
			}
			runs, err := r.engine.store.OpenRuns(ctx, tx, []string{"LEGION-209"})
			if err != nil {
				return err
			}
			for _, run := range runs {
				if run.Ref.Kind() == record.PlaceRetro {
					relaunched = true
					_, err := r.engine.startAgainAt(ctx, tx, *issue, run, StepEnd{Result: ResultStopped})
					return err
				}
			}
			return nil
		})
		if !relaunched {
			t.Fatalf("UNKNOWN: LEGION-209 holds no open retro run after its close to start again")
		}
		retroAwayFrom(t, (*seen)[before:], task, "the relaunch")
	})
}

// runsOfTask is the runs of task of key at generation as the store holds them: the open ones
// (record.Store.OpenRuns, step_starts.go:692-701, run = 'open') and how many rows of any mark it holds
// (step_starts).
func runsOfTask(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, task string) (open []record.Run, rows int) {
	t.Helper()
	for _, run := range openRunsNow(t, pool, key) {
		if run.Ref.Task().String() == task && run.Ref.Generation() == generation {
			open = append(open, run)
		}
	}
	for _, row := range runRows(t, pool, key) {
		if row.task == task && row.generation == int64(generation) {
			rows++
		}
	}
	return open, rows
}

// INFRA-6532: a task waiting at no act, which the Lean copy reads as unstarted, has no open run of a
// step. Its ended runs stay, and the loader still reads them (TestATaskAVersionAddsBackLoadsTheRunsOfTheTaskItRemoved
// in internal/corerun/workflowcore shows one); this test holds the open runs alone. A run of a step
// opens only at a start, and two writes end the run of a step whose task the owner stops: the stop, in
// its own transaction (stopTask's endStopped, plan_stop.go:74-79, 147), and the settle each fact runs,
// since a stopped task or one at no act stands at no step (the core's runOver,
// core/workflow/settle.go:190-193). The test holds the two together: it fails only where neither ends
// the run. A retro run is outside it: runOver keeps a run whose retro is open (settle.go:179-181), and a
// merging task that a version sends back to no act keeps its retro beside the merge open
// (startAtFirstStep returns through waitAtNoAct, plan_stop.go:484-491, before endRetroAtReturn,
// :495-499), until the retro-end fix (INFRA-6532's t-retro-end) lands. Task b implements and x tests,
// each running at its first step, so the scenario's boot opens a run of each. The owner stops x;
// version 2 changes x to need b, which is not done, so the version ends x's stop into a wait at no act
// (startAtFirstStep, plan_stop.go:455, and waitAtNoAct, plan_stop.go:589-604). x then has no open run,
// and the ended row of its run stays. The control: b, running, holds its open run.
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
	if open, _ := runsOfTask(t, pool, root.Key, root.Generation, "x"); len(open) != 1 {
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
	open, rows := runsOfTask(t, pool, root.Key, root.Generation, "x")
	if len(open) != 0 {
		t.Errorf("x, waiting at no act, has the open runs %+v; want none: a stop, or the settle after it, ends the run of the step it stops", open)
	}
	if rows == 0 {
		t.Errorf("UNKNOWN: the store holds no run row of x; want the ended row of the run the boot opened")
	}
	// Control: the reading sees an open run where one stands: b runs its first step.
	if open, _ := runsOfTask(t, pool, root.Key, root.Generation, "b"); len(open) != 1 {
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
// it then (attestationWaitSeen). A merge gate writes it so: the engine's (waitAttestation, from
// transition at engine_transition.go:164-171) and the core's (core/workflow/attest.go's
// waitAttestation, which the adapter saves, corerun/workflowcore/save.go's saveWait).
type attestationWaitWitness struct {
	record.Store
	seen *[]attestationWaitSeen
}

func (s attestationWaitWitness) SetStepWait(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, wait record.StepWait, at *time.Time) error {
	if wait == record.StepWaitAttestation {
		held, found, err := heldTask(ctx, tx, s.Store, issue, generation, task)
		if err != nil {
			return err
		}
		*s.seen = append(*s.seen, attestationWaitSeen{task: task, held: held, found: found})
	}
	return s.Store.SetStepWait(ctx, tx, issue, generation, task, wait, at)
}

// overJoinWait says whether a write of a merge gate's wait for attestation found its task not held,
// waiting for its join, or, where the task has needs, holding no joined head or no input of a join
// that landed.
func overJoinWait(write attestationWaitSeen) bool {
	return !write.found || write.held.StepWait == record.StepWaitJoin ||
		len(write.held.Needs) > 0 && (write.held.JoinedHead == "" || len(write.held.JoinedInputs) == 0)
}

// INFRA-6532, the progress proof's premise on the merge gate's wait: a merge gate writes the wait for
// attestation only over a step whose join landed, never over a wait for the join. A gate runs at a
// task's pass of its last step, the core's on a completion (core/workflow/attest.go) and the engine's
// on a review's approval (engine_transition.go:164-171), and a task's step runs only once the join's
// answer ended its join wait (taskJoined, task_copy.go:116-125). (A request for changes at an
// attester's join writes the wait over the join's by design, returnAttested; no merge gate runs
// there.) The witness reads every write through the engine's store: the engine's own, its core door's
// and the completion route's. Task a implements; m needs a and merges. a passes, so m starts at its
// first step and waits for its join; the join ends, and m's step starts. In the first case m's line is
// one implementer step, which m passes by its completion, so the core's gate runs; in the second it is
// an implementer, then a reviewer step: the reviewer completes at m's passed head, and a maintainer's
// approval of m's pull request at that head ends the round on the review route (review, settleRound,
// review.go:1767-1775), whose transition runs the engine's gate. Either gate is shut, since no read of
// m's head has answered yet, so m waits for its attestation, and at each write of that wait m waited
// for no join and held the head and inputs its join wrote. The control: with m holding a joined head
// and inputs, a write of its wait for attestation made while it waits for its join, after a's pass, is
// read as one over a join wait.
func TestTheMergeGateWaitFollowsTheMoveThatEndedTheWait(t *testing.T) {
	t.Parallel()
	// gate is the fixture with the witness in place: a, implementing, and m, of steps and agents, which
	// needs a and merges, with no joined head before its first join (newAttestationFixture writes one
	// for every task).
	gate := func(t *testing.T, steps []string, agents []claim.Agent) (*attestationFixture, *[]attestationWaitSeen) {
		t.Helper()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "m", steps: steps, agents: agents, needs: []string{"a"}, state: record.TaskWaiting})
		f.clearJoinedHead("m")
		seen := &[]attestationWaitSeen{}
		f.witnessed(attestationWaitWitness{Store: f.engine.store, seen: seen})
		return f, seen
	}
	// joined passes a and ends m's join, checking the writes after each.
	joined := func(t *testing.T, f *attestationFixture, check func(string)) {
		t.Helper()
		key := f.issue.Key
		mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
		check("A's pass")
		if m := tasksOf(t, f.pool, f.engine, key)["m"]; m.State != record.TaskRunning || m.Place != stepPlace(1) || m.StepWait != record.StepWaitJoin {
			t.Fatalf("setup: m after A's pass = %s at %+v waiting %q; want it running at its first step, waiting for its join", m.State, m.Place, m.StepWait)
		}
		joinEnds(t, f.pool, f.engine, key, "m")
		check("m's join")
	}
	// checkOf is the check of seen's writes after each act, and gated fails the test unless m waits
	// for its attestation with a write of that wait seen.
	checkOf := func(t *testing.T, seen *[]attestationWaitSeen) func(string) {
		return func(after string) {
			t.Helper()
			for _, write := range *seen {
				if overJoinWait(write) {
					t.Errorf("after %s, the wait for attestation of task %s was written while the task (found %t) stood %s at %+v waiting %q with joined inputs %v; want it waiting for no join, its join landed",
						after, write.task, write.found, write.held.State, write.held.Place, write.held.StepWait, write.held.JoinedInputs)
				}
			}
		}
	}
	gated := func(t *testing.T, f *attestationFixture, seen *[]attestationWaitSeen) {
		t.Helper()
		m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
		written := 0
		for _, write := range *seen {
			if write.task == "m" {
				written++
			}
		}
		if m.StepWait != record.StepWaitAttestation || written == 0 {
			t.Fatalf("UNKNOWN: m after its last step's pass = %s at %+v waiting %q, with %d writes of its attestation wait seen; want it waiting for attestation at its merge's gate, the wait written",
				m.State, m.Place, m.StepWait, written)
		}
	}
	t.Run("the core's gate on a completion", func(t *testing.T) {
		t.Parallel()
		f, seen := gate(t, []string{"implementer"}, []claim.Agent{"impl-m"})
		check := checkOf(t, seen)
		joined(t, f, check)
		mustTake(t, "M's implementation", f.complete("m", claim.RoleImplementer, "impl-m", "", "m-report"))
		check("m's pass")
		gated(t, f, seen)
	})
	t.Run("the engine's gate on an approval", func(t *testing.T) {
		t.Parallel()
		f, seen := gate(t, []string{"implementer", "reviewer"}, []claim.Agent{"impl-m", "rev-m"})
		check := checkOf(t, seen)
		joined(t, f, check)
		mustTake(t, "M's implementation", f.complete("m", claim.RoleImplementer, "impl-m", "", "m-report"))
		check("m's implementation")
		m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
		if m.State != record.TaskRunning || m.Place != stepPlace(2) || m.StepWait != record.StepWaitNone || m.PassedHead == "" {
			t.Fatalf("setup: m after its implementation = %s at %+v waiting %q, passed head %q; want it running at its review, waiting for nothing, its head passed",
				m.State, m.Place, m.StepWait, m.PassedHead)
		}
		mustTake(t, "M's review", f.complete("m", claim.RoleReviewer, "rev-m", "", "m-review"))
		check("m's review")
		if reviewed := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; reviewed.Place != stepPlace(2) || reviewed.StepWait != record.StepWaitNone {
			t.Fatalf("setup: m after its reviewer's completion = %s at %+v waiting %q; want it at its review, waiting for the review that ends the round",
				reviewed.State, reviewed.Place, reviewed.StepWait)
		}
		pull := f.pulls["m"]
		pull.HeadSHA = m.PassedHead
		seedPR(t, f.pool, pull)
		approval := intake.PullRequestReview{Repo: pull.Repo, Number: pull.Number, ID: 2, SubmittedAt: stepClock.Add(time.Hour), State: "approved",
			CommitID: m.PassedHead, HeadSHA: m.PassedHead, Author: "maintainer", AuthorCanWrite: true, Body: "Ship it."}
		mustTake(t, "the approval", applyFactsRaw(t, f.pool, f.engine)("approve-m", approval))
		check("m's approval")
		gated(t, f, seen)
	})
	t.Run("control: the witness reads a join wait", func(t *testing.T) {
		t.Parallel()
		f, seen := gate(t, []string{"implementer"}, []claim.Agent{"impl-m"})
		mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
		a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			// m holds a joined head and its input, so only its wait for its join can make the write read as
			// one over a join wait.
			if err := record.NewStore().SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "m", "head-m", map[string]string{"a": a.PassedHead}); err != nil {
				return err
			}
			since := stepClock
			return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "m", record.StepWaitAttestation, &since)
		})
		if !slices.ContainsFunc(*seen, func(write attestationWaitSeen) bool { return write.task == "m" && overJoinWait(write) }) {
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
		if row == fmt.Sprintf("x at %d", waitGeneration) {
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

// INFRA-6532, the progress proof's premise on a start (Fact.lean's EngineWrite.engineMove and
// readyJoin): while an issue's change verifies, no task starts and no join is asked. startReady and
// the move it makes (moveTask, waitForJoin) read no phase. On main one caller, afterVersion
// (plan_given.go:734), starts ready tasks with no verifying guard. Its guard and test are on
// infra-6532/version-in-verifying-go. This test holds the phase start alone: the gate's opening
// returns out of admitted before it starts any task (gateOpened, engine_phase_start.go:438). The child
// stands in verifying after its merge with x waiting, its needs done, and its tree does not linger, so
// only the phase can stop the gate; its phase start (StartFirstPhase) leaves x waiting at no act, with
// no start and no join queued. The control: the same plan with the child at admitted, whose phase start
// starts x at its first step and asks its join, and once the join ends queues x's start.
func TestNoStartWhileTheChangeVerifies(t *testing.T) {
	t.Parallel()
	t.Run("the phase start", func(t *testing.T) {
		t.Parallel()
		rig := readyChild(t, phase.Verifying)
		if before := xStartsOf(t, rig); !before.unstarted() {
			t.Fatalf("setup: x = %s at %+v with %d starts and %d joins; want it waiting at no act, nothing queued",
				before.task.State, before.task.Place, before.starts, before.joins)
		}
		// The gate returns on a lingering tree as well as on the phase (engine_phase_start.go:438), so a
		// tree that lingers would make this case pass blind to the verifying guard.
		child := rig.issue(waitChild)
		var lingers bool
		seedRecord(t, rig.pool, func(tx pgx.Tx) (err error) {
			lingers, err = record.TreeLingers(t.Context(), rig.engine.store, tx, child.Tree)
			return err
		})
		if lingers {
			t.Fatalf("UNKNOWN: %s's tree %s lingers; want it not lingering, so only the verifying phase can stop the gate", waitChild, child.Tree)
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
			t.Fatalf("control: after the phase start at admitted, x = %s at %+v waiting %q with %d joins; want it running at its first step, its join asked",
				got.task.State, got.task.Place, got.task.StepWait, got.joins)
		}
		joinEnds(t, rig.pool, rig.engine, waitChild, "x")
		if got := xStartsOf(t, rig); got.starts == 0 {
			t.Errorf("control: after x's join at admitted, x = %s at %+v waiting %q with %d starts; want its start queued: the reading counts a start where one is queued",
				got.task.State, got.task.Place, got.task.StepWait, got.starts)
		}
	})
}
