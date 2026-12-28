package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const stepRecordsModelB = "stand-in/model-b"

var plannedRound = api.HandoffCompleteRequest{Summary: "planned"}

var implementedRound = api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}

func TestAStepRecordCountsTheCallsOfItsAgent(t *testing.T) {
	t.Parallel()
	t.Run("a completion counts the calls of two models", func(t *testing.T) {
		t.Parallel()
		r := newStepRecordsRig(t, 1)
		clock := holdReadClock(r)
		planner := twoModelsAnswer(r)
		_, before := clock.armed(streamDrainBound)
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		if _, after := clock.armed(streamDrainBound); after <= before {
			t.Fatalf("the planner's completion armed no bound for its read of the planner's calls: %d bounds armed before it, %d after", before, after)
		}
		if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool { return readBoundsArmed(clock) == 0 }) {
			live, total := clock.armed(streamDrainBound)
			t.Fatalf("%d of the %d bounds armed for a read stay armed, want each stopped once its reads returned, with none fired", live, total)
		}
		twoModelsCounted(r, planner, "passed", "agent")
	})
	t.Run("a stop by the tree's architect counts the calls of the agent it stops", func(t *testing.T) {
		t.Parallel()
		r := newStepRecordsRig(t, 1)
		planner := twoModelsAnswer(r)
		stopTheTask(r)
		twoModelsCounted(r, planner, "stopped", "TaskStopped")
	})
	t.Run("a second run counts from the read its start used", func(t *testing.T) {
		t.Parallel()
		r := newStepRecordsRig(t, 1)
		implementer := implementAgain(r)
		implementer.take()
		implementer.answer()
		r.finish(implementer, "implement", implementedRound, phase.Testing)
		r.waitModels(r.key, 2, 1, stepModels{result: "passed", setModel: stepRecordsModel,
			answers: answerList(answerOf(stepRecordsModel, 5)), model: stepRecordsModel})
		r.waitModels(r.key, 2, 2, stepModels{result: "passed", setModel: stepRecordsModel,
			answers: answerList(answerOf(stepRecordsModel, 2)), model: stepRecordsModel})
	})
	t.Run("a run counts across a restart of the daemon", func(t *testing.T) {
		t.Parallel()
		r := newStepRecordsRig(t, 1)
		implementer := implementAgain(r)
		implementer.take()
		implementer.answer()
		r.restart()
		implementer.ownTurn()
		r.finish(implementer, "implement", implementedRound, phase.Testing)
		r.waitModels(r.key, 2, 2, stepModels{result: "passed", setModel: stepRecordsModel,
			answers: answerList(answerOf(stepRecordsModel, 3)), model: stepRecordsModel})
	})
	t.Run("a run with no call names an empty list", func(t *testing.T) {
		t.Parallel()
		r := newStepRecordsRig(t, 1)
		planner := r.worker(claim.RolePlanner)
		planner.takeQuietly()
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitModels(r.key, 1, 1, stepModels{result: "passed", setModel: stepRecordsModel, answers: answerList(), model: ""})
	})
	t.Run("closing the tree counts a child's stopped step", func(t *testing.T) {
		t.Parallel()
		r := newStepRecordsRig(t, 1)
		child, number := r.seedChildInReviewing()
		own := r.tokenOf(child, claim.RoleImplementer)
		if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{
			Token: own, Project: r.project, Tree: r.key, Issue: child, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		}); err != nil {
			t.Fatalf("record the unfinished launch of %s's implementer: %v", child, err)
		}
		writePrompt(t, r.cfg, own)
		r.restart()
		childImpl := r.workerOf(child, claim.RoleImplementer)
		r.publishReview(number, "CHANGES_REQUESTED")
		r.waitPhaseOf(child, phase.Implementing)
		childImpl.take()
		childImpl.answer()
		r.personMoves(record.DoneStatus, "issue.closed")
		stopped := r.waitModels(child, 2, 1, stepModels{result: "stopped", setModel: stepRecordsModel,
			answers: answerList(answerOf(stepRecordsModel, 2)), model: stepRecordsModel})
		r.waitUsedRead("the read of "+string(own)+" that the start of "+stopped.ID+" used", func(line usedRead) bool {
			return line.Side == "start" && line.Step == stopped.ID && line.Claim == string(own)
		})
		r.waitUsedRead("the read of "+string(own)+" that the end of "+stopped.ID+" used", func(line usedRead) bool {
			return line.Side == "end" && line.Step == stopped.ID && line.Claim == string(own)
		})
	})
	t.Run("closing the tree reads a child whose step starts during the read", func(t *testing.T) {
		t.Parallel()
		var child string
		var number int
		r := newStepRecordsRig(t, 1, func(r *stepRecordsRig) {
			child, number = r.seedChildInReviewing()
			own := r.tokenOf(child, claim.RoleImplementer)
			if _, err := r.st.AdmitClaim(t.Context(), supervise.Claim{
				Token: own, Project: r.project, Tree: r.key, Issue: child, Role: claim.RoleImplementer,
				Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
			}); err != nil {
				t.Fatalf("record the unfinished launch of %s's implementer: %v", child, err)
			}
			writePrompt(t, r.cfg, own)
		})
		clock := holdReadClock(r)
		childImpl := r.workerOf(child, claim.RoleImplementer)
		planner := r.worker(claim.RolePlanner)
		planner.takeQuietly()
		r.waitPhaseOf(child, phase.Reviewing)

		requested := make(chan []claim.Token, 1)
		release := make(chan struct{})
		resume := sync.OnceFunc(func() { close(release) })
		t.Cleanup(resume)
		var held atomic.Bool
		r.onRead(func(agents []claim.Token, reads workflow.FactReads) {
			if _, _, ok := readOf(reads, planner.token); !ok || !held.CompareAndSwap(false, true) {
				return
			}
			requested <- slices.Clone(agents)
			<-release
		})
		r.personMoves(record.DoneStatus, "issue.closed")
		agents := testwait.Receive(t, "the tree close's read of the planner's totals", requested)
		if !r.built.connected(childImpl.token) {
			t.Fatalf("child worker %s has no connection during the tree close's totals read", childImpl.token)
		}

		r.publishReview(number, "CHANGES_REQUESTED")
		var started stepRecordRead
		r.waitStepsOf(child, "the child's implementing step to start during the tree close's totals read", func(read stepRecordsRead) error {
			got := read.find("step", 2, 1)
			if got.ID == "" || got.StartedAt == nil || got.EndedAt != nil || got.Agent != string(childImpl.token) {
				return fmt.Errorf("the child's implementing step is %+v, want an open run by %s", got, childImpl.token)
			}
			started = got
			return nil
		})
		childImpl.takeQuietly()
		childImpl.answer()
		_, armedBeforeReplay := clock.armed(streamDrainBound)
		resume()
		var stopped stepRecordRead
		r.waitStepsOf(child, "the tree close to stop the child's implementing step", func(read stepRecordsRead) error {
			got := read.find("step", 2, 1)
			if got.ID != started.ID || got.EndedAt == nil || got.Result != "stopped" {
				return fmt.Errorf("the child's implementing step is %+v, want run %s stopped", got, started.ID)
			}
			stopped = got
			return nil
		})
		if !slices.Contains(agents, childImpl.token) {
			t.Fatalf("tree close totals requested %v, missing connected child worker %s whose step %s it stopped", agents, childImpl.token, started.ID)
		}
		if want := answerList(answerOf(stepRecordsModel, 1)); !sameAnswers(stopped.Answers, want) {
			t.Fatalf("stopped child run %s counted %s, want %s for the model call before replay", stopped.ID, answersText(stopped.Answers), answersText(want))
		}
		if _, armed := clock.armed(streamDrainBound); armed != armedBeforeReplay {
			t.Fatalf("replaying the tree close armed %d new five-second read bounds, want none", armed-armedBeforeReplay)
		}
	})
}

func TestAStepRecordSaysWhenItDoesNotKnow(t *testing.T) {
	t.Parallel()
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{})
	rig := func(t *testing.T) *stepRecordsRig {
		t.Helper()
		return newStepRecordsRigWith(t, newLiveProofOn(t, workflowNATS(t)), dispatch, 1)
	}
	t.Run("a launch that exited with no final totals", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		implementer := implementAgain(r)
		implementer.take()
		implementer.exit(false)
		implementer.relaunched()
		implementer.take()
		r.finish(implementer, "implement", implementedRound, phase.Testing)
		r.waitModels(r.key, 2, 2, stepModels{result: "passed", setModel: stepRecordsModel, model: stepRecordsModel})
	})
	t.Run("an agent with no connection when its step stops", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		clock := holdReadClock(r)
		implementer := implementAgain(r)
		implementer.take()
		implementer.disconnect()
		stopTheTask(r)
		if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool { return readBoundsArmed(clock) == 0 }) {
			t.Fatalf("%d bounds of a read stay armed after the stop, want none: a read of %s with no connection waits on no bound", readBoundsArmed(clock), implementer.token)
		}
		if read := r.waitEmptyRead(implementer.token, "no connection"); read.Waited != 0 {
			t.Fatalf("the read of %s with no connection waited %s on the read's own held clock, want 0", implementer.token, read.Waited)
		}
		r.waitModels(r.key, 2, 2, stepModels{result: "stopped", setModel: stepRecordsModel, model: stepRecordsModel})
	})
	t.Run("an agent that answers no read within the bound", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		clock := holdReadClock(r)
		implementer := implementAgain(r)
		implementer.take()
		implementer.holdReads.Store(true)
		completeAtTheBound(r, clock, implementer, "implement", implementedRound, "the implementer answered no read")
		implementer.holdReads.Store(false)
		if read := r.waitEmptyRead(implementer.token, "no answer within the bound"); read.Waited != streamDrainBound {
			t.Fatalf("the read of %s that met its bound waited %s on the held clock, want exactly the bound, %s", implementer.token, read.Waited, streamDrainBound)
		}
		implementer.endTurn()
		r.waitPhase(phase.Testing)
		r.waitModels(r.key, 2, 2, stepModels{result: "passed", setModel: stepRecordsModel, model: stepRecordsModel})
	})
	t.Run("a connected child whose end totals read expires during tree close", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		child, number := r.seedChildInReviewing()
		own := r.tokenOf(child, claim.RoleImplementer)
		if _, err := r.st.AdmitClaim(t.Context(), supervise.Claim{
			Token: own, Project: r.project, Tree: r.key, Issue: child, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		}); err != nil {
			t.Fatalf("record the unfinished launch of %s's implementer: %v", child, err)
		}
		writePrompt(t, r.cfg, own)
		r.restart()
		childImpl := r.workerOf(child, claim.RoleImplementer)
		r.publishReview(number, "CHANGES_REQUESTED")
		r.waitPhaseOf(child, phase.Implementing)
		childImpl.take()
		childImpl.answer()
		start := r.waitUsedRead("the start of the child's implementing step to use its totals", func(line usedRead) bool {
			return line.Issue == child && line.Claim == string(own) && line.Side == "start"
		})
		if !r.built.connected(childImpl.token) {
			t.Fatalf("child worker %s has no connection before the tree closes", childImpl.token)
		}

		clock := holdReadClock(r)
		childImpl.holdReads.Store(true)
		t.Cleanup(func() { childImpl.holdReads.Store(false) })
		r.personMoves(record.DoneStatus, "issue.closed")
		testwait.WithinPolling(t, stepRecordsWait, 20*time.Millisecond, "the tree close to bound its totals read", func() bool {
			return readBoundsArmed(clock) == 1
		})
		clock.advance(streamDrainBound)
		if fired := clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("the tree close fired %d totals read bounds, want one", fired)
		}
		if read := r.waitEmptyRead(own, "no answer within the bound"); read.Waited != streamDrainBound {
			t.Fatalf("the child's read waited %s, want %s", read.Waited, streamDrainBound)
		}
		stopped := r.waitModels(child, 2, 1, stepModels{result: "stopped", setModel: stepRecordsModel, model: stepRecordsModel})
		if stopped.ID != start.Step {
			t.Fatalf("tree close stopped step %s, want the step %s whose start had totals", stopped.ID, start.Step)
		}
		for _, line := range r.usedReads() {
			if line.Step == stopped.ID && line.Side == "end" {
				t.Fatalf("the end of %s used the read %+v, want none after its deadline", stopped.ID, line)
			}
		}
	})
	t.Run("a model whose name is outside the form", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		planner := r.worker(claim.RolePlanner)
		planner.take()
		planner.model = "stand-in/model with space"
		planner.answer()
		planner.model = stepRecordsModel
		planner.answer()
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitModels(r.key, 1, 1, stepModels{result: "passed", setModel: stepRecordsModel, model: stepRecordsModel})
	})
	t.Run("more models than a record names", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		planner := r.worker(claim.RolePlanner)
		planner.take()
		for n := range 16 {
			planner.model = fmt.Sprintf("stand-in/m-%02d", n+1)
			planner.answer()
		}
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitModels(r.key, 1, 1, stepModels{result: "passed", setModel: stepRecordsModel, model: "stand-in/m-16"})
	})
	t.Run("a launch that exited after the fact's read", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		r.plan()
		r.implement()
		r.test()
		reviewer := r.worker(claim.RoleReviewer)
		reviewer.take()
		reviewer.endTurn()
		implementer := r.worker(claim.RoleImplementer)
		implementer.mu.Lock()
		sh := implementer.sh
		implementer.mu.Unlock()
		implementer.reportActivity(r.d, sh, claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}})
		reached, done := make(chan struct{}), make(chan struct{})
		relaunchDone := sync.OnceFunc(func() { close(done) })
		t.Cleanup(relaunchDone)
		var acted atomic.Bool
		var read uint64
		r.onRead(func(_ []claim.Token, reads workflow.FactReads) {
			key, _, ok := readOf(reads, implementer.token)
			if !ok || !acted.CompareAndSwap(false, true) {
				return
			}
			read = key.Generation
			close(reached)
			<-done
		})
		gone := r.d.claim(implementer.token).Generation
		r.publishReview(r.number, "CHANGES_REQUESTED")
		select {
		case <-reached:
		case <-time.After(stepRecordsWait):
			t.Fatalf("no fact read the calls of %s within %s of the request for changes", implementer.token, stepRecordsWait)
		}
		if read != gone {
			t.Fatalf("the held fact read launch %d of %s, want launch %d, the one about to exit", read, implementer.token, gone)
		}
		implementer.exit(false)
		implementer.relaunched()
		if told := implementer.takeQuietly(); !(supervise.Delivery{ID: told.DeliveryID}).Relaunch() {
			t.Fatalf("the next launch of %s was first prompted with delivery %q, want the daemon's own delivery of what its relaunch ended", implementer.token, told.DeliveryID)
		}
		implementer.endTurn()
		relaunchDone()
		r.waitPhase(phase.Implementing)
		r.onRead(nil)
		implementer.take()
		r.finish(implementer, "implement", implementedRound, phase.Testing)
		again := r.waitModels(r.key, 2, 2, stepModels{result: "passed", setModel: stepRecordsModel, model: stepRecordsModel})
		r.waitUsedRead("the read of "+string(implementer.token)+" that the end of "+again.ID+" used", func(line usedRead) bool {
			return line.Side == "end" && line.Step == again.ID && line.Claim == string(implementer.token) && line.Generation > gone
		})
		for _, line := range r.usedReads() {
			if line.Side == "start" && line.Step == again.ID {
				t.Fatalf("the start of %s used the read %+v, want none: the fact read only launch %d of %s, which had exited by its transaction", again.ID, line, gone, implementer.token)
			}
		}
	})
	t.Run("a merge whose merger is still starting", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		r.plan()
		r.implement()
		r.test()
		r.review("APPROVED", phase.Accepting)
		release := r.holdSpawns()
		r.accept()
		merger := r.token(claim.RoleMerger)
		r.awaitLaunch(merger)
		r.github.merged(r.number)
		r.publishMergeOf(r.number, r.key, stepRecordsHead, "main")
		r.waitPhase(phase.Done)
		r.waitKindModels(r.key, "merge", 0, 1, stepModels{result: "passed"})
		if c := r.d.claim(merger); !claimHeldIn(c, supervise.StateLaunching, nil) {
			t.Fatalf("%s is served %s (inTurn %t) once the merge's record ended, want %s: the walk holds its Spawn", merger, c.State, c.InTurn, api.ClaimStarting)
		}
		release()
	})
}

func TestAStepRecordAddsTheCallsOfTwoLaunches(t *testing.T) {
	t.Parallel()
	t.Run("the final totals of one launch and the reads of the next", func(t *testing.T) {
		t.Parallel()
		r := newStepRecordsRig(t, 1)
		implementer := implementAgain(r)
		implementer.take()
		implementer.exit(true)
		implementer.relaunched()
		implementer.take()
		r.finish(implementer, "implement", implementedRound, phase.Testing)
		r.waitModels(r.key, 2, 2, stepModels{result: "passed", setModel: stepRecordsModel,
			answers: answerList(answerOf(stepRecordsModel, 2)), model: stepRecordsModel})
	})
	t.Run("two launches on two set models", func(t *testing.T) {
		t.Parallel()
		r := newStepRecordsRig(t, 1)
		implementer := implementAgain(r)
		implementer.take()
		implementer.exit(true)
		implementer.mu.Lock()
		implementer.setModel = stepRecordsModelB
		implementer.mu.Unlock()
		implementer.model = stepRecordsModelB
		implementer.relaunched()
		implementer.take()
		r.finish(implementer, "implement", implementedRound, phase.Testing)
		r.waitModels(r.key, 2, 2, stepModels{result: "passed", setModel: "",
			answers: answerList(answerOf(stepRecordsModel, 1), answerOf(stepRecordsModelB, 1)), model: stepRecordsModelB})
	})
	t.Run("final totals kept after the next launch came up", func(t *testing.T) {
		t.Parallel()
		r := newStepRecordsRig(t, 1)
		planner, _ := r.plannerTakes()
		kept := make(chan struct{})
		var once sync.Once
		keep := func() { once.Do(func() { close(kept) }) }
		t.Cleanup(keep)
		r.tune = func(o *overrides) {
			o.beforeKeepFinal = func(stream.FinalTotals) { <-kept }
			o.finalsWaitBegan = func([]claim.Token) { keep() }
		}
		r.restart()
		planner.exit(true)
		r.relaunchTakes(planner)
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitModels(r.key, 1, 1, stepModels{result: "passed", setModel: stepRecordsModel,
			answers: answerList(answerOf(stepRecordsModel, 2)), model: stepRecordsModel})
		if lines := linesOf(t, r.logs, finalsWaitLine); len(lines) != 0 {
			t.Fatalf("a fact went on at its bound while the final totals were held, so the write did not end the wait: %v", lines)
		}
	})
	t.Run("final totals kept after the step's end", func(t *testing.T) {
		t.Parallel()
		r := newStepRecordsRig(t, 1)
		planner, _ := r.plannerTakes()
		kept := make(chan struct{})
		keep := sync.OnceFunc(func() { close(kept) })
		t.Cleanup(keep)
		r.tune = func(o *overrides) {
			o.beforeKeepFinal = func(stream.FinalTotals) { <-kept }
		}
		r.restart()
		planner.exit(true)
		r.relaunchTakes(planner)
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitModels(r.key, 1, 1, stepModels{result: "passed", setModel: "", model: stepRecordsModel})
		if lines := linesOf(t, r.logs, finalsWaitLine); len(lines) == 0 {
			t.Fatal("planning ended not knowing its calls with no fact gone on at its bound, so the held write was not what it lacked")
		}
		keep()
		r.waitModels(r.key, 1, 1, stepModels{result: "passed", setModel: stepRecordsModel,
			answers: answerList(answerOf(stepRecordsModel, 2)), model: stepRecordsModel})
	})
	t.Run("a harness that exits during a fact's read", func(t *testing.T) {
		t.Parallel()
		r := newStepRecordsRig(t, 1)
		implementer := implementAgain(r)
		implementer.take()
		kept := make(chan struct{})
		var once sync.Once
		keep := func() { once.Do(func() { close(kept) }) }
		t.Cleanup(keep)
		r.tune = func(o *overrides) {
			o.beforeKeepFinal = func(stream.FinalTotals) { <-kept }
			o.finalsWaitBegan = func([]claim.Token) { keep() }
		}
		r.restart()
		implementer.harnessExits.Store(true)
		stopTheTask(r)
		r.waitModels(r.key, 2, 2, stepModels{result: "stopped", setModel: stepRecordsModel,
			answers: answerList(answerOf(stepRecordsModel, 1)), model: ""})
		if lines := linesOf(t, r.logs, finalsWaitLine); len(lines) != 0 {
			t.Fatalf("a fact went on at its bound while the final totals were held, so the write did not end the wait: %v", lines)
		}
	})
}

//nolint:paralleltest // intake.UseTestHooks sets the process's hooks.
func TestAStepAwaitsBothFinalsThatStartedAfterTheSample(t *testing.T) {
	r := newStepRecordsRig(t, 1)
	planner := r.worker(claim.RolePlanner)
	planner.takeQuietly()
	first := r.d.claim(planner.token).Generation
	owner := r.worker(claim.RoleArchitect).token

	middleStarted := make(chan stream.FinalTotals, 1)
	lastStarted := make(chan stream.FinalTotals, 1)
	middleHeld, lastHeld := make(chan struct{}), make(chan struct{})
	keepMiddle := sync.OnceFunc(func() { close(middleHeld) })
	keepLast := sync.OnceFunc(func() { close(lastHeld) })
	t.Cleanup(keepMiddle)
	t.Cleanup(keepLast)
	r.tune = func(o *overrides) {
		o.beforeKeepFinal = func(final stream.FinalTotals) {
			if final.Claim != planner.token {
				return
			}
			switch final.Generation {
			case first + 1:
				middleStarted <- final
				<-middleHeld
			case first + 2:
				lastStarted <- final
				<-lastHeld
			}
		}
	}
	r.restart()
	planner.exit(true)
	r.relaunchTakes(planner)
	clock := holdReadClock(r)

	sampled := make(chan record.LaunchRead, 1)
	sampleHeld, settleHeld := make(chan struct{}), make(chan struct{})
	allowSample := sync.OnceFunc(func() { close(sampleHeld) })
	allowSettlement := sync.OnceFunc(func() { close(settleHeld) })
	t.Cleanup(allowSample)
	t.Cleanup(allowSettlement)
	var held, heldReplay atomic.Bool
	r.onRead(func(_ []claim.Token, reads workflow.FactReads) {
		if sample, ok := reads[record.LaunchKey{Claim: planner.token, Generation: first + 1}]; ok && held.CompareAndSwap(false, true) {
			sampled <- sample
			<-sampleHeld
		}
	})
	const eventID = "stop-after-two-workers-send-finals"
	beforeSettle := make(chan struct{}, 1)
	restore := intake.UseTestHooks(intake.TestHooks{AfterPullRequestKeys: func(_ context.Context, source, id string, _ intake.Fact) {
		if source == "test" && id == eventID && held.Load() && heldReplay.CompareAndSwap(false, true) {
			beforeSettle <- struct{}{}
			<-settleHeld
		}
	}})
	defer restore()
	stopped := make(chan error, 1)
	go func() {
		result, err := r.apply(t.Context(), "test", eventID, intake.TaskStopped{
			Issue: r.key, Task: "default", By: owner, Generation: 1,
		})
		if err == nil && result.Refusal != nil {
			err = fmt.Errorf("stop refused: %v", result.Refusal)
		}
		stopped <- err
	}()

	sample := testwait.Receive(t, "one call sampled on the second launch", sampled)
	if want := []shimwire.ModelCount{{Model: stepRecordsModel, Calls: 1}}; !slices.Equal(sample.Totals.Counts, want) {
		t.Fatalf("sampled calls %v, want %v", sample.Totals.Counts, want)
	}
	planner.answer()
	planner.exit(true)
	middle := testwait.Receive(t, "the second launch's held final write", middleStarted)
	if want := []shimwire.ModelCount{{Model: stepRecordsModel, Calls: 2}}; !slices.Equal(middle.Totals.Counts, want) {
		t.Fatalf("the second launch sent %v, want %v", middle.Totals.Counts, want)
	}
	r.relaunchTakes(planner)
	allowSample()
	testwait.Receive(t, "the stop replaying its transaction after sampling", beforeSettle)

	planner.mu.Lock()
	planner.read++
	totals := planner.totalsLocked()
	planner.mu.Unlock()
	planner.send(shimwire.ModelTotalsFinal{Totals: totals})
	last := testwait.Receive(t, "the third launch's final write beginning during settlement", lastStarted)
	if want := []shimwire.ModelCount{{Model: stepRecordsModel, Calls: 1}}; !slices.Equal(last.Totals.Counts, want) {
		t.Fatalf("the third launch sent %v, want %v", last.Totals.Counts, want)
	}
	var generation int64
	var live bool
	var pendingFinals int
	if err := r.st.Pool().QueryRow(t.Context(), `select generation, locator is not null,
		(select count(*) from claim_launches where claim = $1 and generation in ($2, $3) and final is not null)
		from claims where token = $1`, string(planner.token), int64(middle.Generation), int64(last.Generation)).
		Scan(&generation, &live, &pendingFinals); err != nil {
		t.Fatal(err)
	}
	if generation != int64(last.Generation) || !live || pendingFinals != 0 {
		t.Fatalf("at settlement the current launch was %d, live %t, with %d finals stored, want live launch %d with neither final stored",
			generation, live, pendingFinals, last.Generation)
	}
	clock.advance(streamDrainBound)
	if fired := clock.fire(streamDrainBound); fired != 1 {
		t.Fatalf("the held stop fired %d totals read bounds, want one", fired)
	}
	allowSettlement()
	if err := testwait.Receive(t, "the stop with both finals still held", stopped); err != nil {
		t.Fatal(err)
	}

	var step string
	var awaits []int64
	wantAwaits := []int64{int64(middle.Generation), int64(last.Generation)}
	if err := r.st.Pool().QueryRow(t.Context(), `select id, awaits from step_late_counts where issue = $1 and agent = $2`,
		r.key, string(planner.token)).Scan(&step, &awaits); err != nil || !slices.Equal(awaits, wantAwaits) {
		t.Fatalf("the stopped step awaits %v (%v), want both uncommitted finals %v", awaits, err, wantAwaits)
	}
	keepLast()
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "only the second launch's final to remain pending", func() bool {
		var pending []int64
		err := r.st.Pool().QueryRow(t.Context(), `select awaits from step_late_counts where id = $1`, step).Scan(&pending)
		return err == nil && slices.Equal(pending, wantAwaits[:1])
	})
	keepMiddle()
	r.waitStepsOf(r.key, "the stopped step to count both delayed finals", func(read stepRecordsRead) error {
		got := read.find("step", 1, 1)
		if got.ID != step || got.Result != "stopped" || !sameAnswers(got.Answers, answerList(answerOf(stepRecordsModel, 3))) {
			return fmt.Errorf("the planning step %s ended as %s with answers %s, want stopped step %s with three calls",
				got.ID, got.Result, answersText(got.Answers), step)
		}
		return nil
	})
}

//nolint:paralleltest // intake.UseTestHooks sets the process's hooks.
func TestAStepAwaitsTheFinalQueuedBeforeItsStop(t *testing.T) {
	testAStepAwaitsTheQueuedFinal(t, beforeSettlementRead)
}

//nolint:paralleltest // intake.UseTestHooks sets the process's hooks.
func TestAStepAwaitsTheFinalAcceptedAfterItsSettlementRead(t *testing.T) {
	testAStepAwaitsTheQueuedFinal(t, afterSettlementRead)
}

//nolint:paralleltest // intake.UseTestHooks sets the process's hooks.
func TestAStepDoesNotAwaitTheFinalAcceptedAfterItsCutoff(t *testing.T) {
	testAStepAwaitsTheQueuedFinal(t, afterFinalCutoff)
}

type finalArrival int

const (
	beforeSettlementRead finalArrival = iota
	afterSettlementRead
	afterFinalCutoff
)

func testAStepAwaitsTheQueuedFinal(t *testing.T, arrival finalArrival) {
	t.Helper()
	r := newStepRecordsRig(t, 1)
	planner := r.worker(claim.RolePlanner)
	planner.takeQuietly()
	first := r.d.claim(planner.token).Generation
	owner := r.worker(claim.RoleArchitect).token

	started := make(chan uint64, 2)
	held := map[uint64]chan struct{}{first + 1: make(chan struct{}), first + 2: make(chan struct{})}
	keepSecond := sync.OnceFunc(func() { close(held[first+1]) })
	keepThird := sync.OnceFunc(func() { close(held[first+2]) })
	defer keepSecond()
	defer keepThird()
	supervisors := make(chan *supervisor, 1)
	r.tune = func(o *overrides) {
		o.bootSupervisor = func(sup *supervisor) { supervisors <- sup }
		o.beforeKeepFinal = func(final stream.FinalTotals) {
			if release, ok := held[final.Generation]; final.Claim == planner.token && ok {
				started <- final.Generation
				<-release
			}
		}
	}
	r.restart()
	sup := testwait.Receive(t, "the restarted supervisor", supervisors)
	planner.exit(true)
	r.relaunchTakes(planner)
	clock := holdReadClock(r)

	sampled, allowSample := make(chan struct{}, 1), make(chan struct{})
	resumeSample := sync.OnceFunc(func() { close(allowSample) })
	defer resumeSample()
	var heldSample, heldReplay atomic.Bool
	r.onRead(func(_ []claim.Token, reads workflow.FactReads) {
		key := record.LaunchKey{Claim: planner.token, Generation: first + 1}
		if _, ok := reads[key]; ok && heldSample.CompareAndSwap(false, true) {
			sampled <- struct{}{}
			<-allowSample
		}
	})
	const eventID = "stop-with-a-final-still-in-the-stream-queue"
	settling, allowSettlement := make(chan struct{}, 1), make(chan struct{})
	resumeSettlement := sync.OnceFunc(func() { close(allowSettlement) })
	defer resumeSettlement()
	settled, allowCommit := make(chan struct{}, 1), make(chan struct{})
	resumeCommit := sync.OnceFunc(func() { close(allowCommit) })
	defer resumeCommit()
	var heldCommit atomic.Bool
	holdCommit := func() {
		if heldCommit.CompareAndSwap(false, true) {
			settled <- struct{}{}
			<-allowCommit
		}
	}
	restore := intake.UseTestHooks(intake.TestHooks{AfterPullRequestKeys: func(_ context.Context, source, id string, _ intake.Fact) {
		if source == "test" && id == eventID && heldSample.Load() && heldReplay.CompareAndSwap(false, true) {
			settling <- struct{}{}
			<-allowSettlement
		}
	}, Applied: func(ctx context.Context, source, id string, _ intake.Fact) {
		if source != "test" || id != eventID || !heldReplay.Load() {
			return
		}
		switch arrival {
		case afterSettlementRead:
			holdCommit()
		case afterFinalCutoff:
			pg.BeforeCommit(ctx, func(context.Context, pgx.Tx) error {
				holdCommit()
				return nil
			})
		}
	}})
	defer restore()
	stopped := make(chan error, 1)
	go func() {
		result, err := r.apply(t.Context(), "test", eventID, intake.TaskStopped{
			Issue: r.key, Task: "default", By: owner, Generation: 1,
		})
		if err == nil && result.Refusal != nil {
			err = fmt.Errorf("stop refused: %v", result.Refusal)
		}
		stopped <- err
	}()

	testwait.Receive(t, "the stop sampling launch two", sampled)
	planner.answer()
	for _, generation := range []uint64{first + 1, first + 2} {
		planner.exit(true)
		if got := testwait.Receive(t, "the superseded launch's held write", started); got != generation {
			t.Fatalf("launch %d began writing, want launch %d", got, generation)
		}
		r.relaunchTakes(planner)
	}
	resumeSample()
	testwait.Receive(t, "the stop entering settlement after the sampler returned", settling)

	r.built.mu.Lock()
	listener := r.built.conns.(*stream.Listener)
	r.built.mu.Unlock()
	conn, connected := listener.Conn(planner.token)
	if !connected {
		t.Fatal("the fourth launch has no worker stream")
	}
	sup.mu.Lock()
	resumePump := sync.OnceFunc(sup.mu.Unlock)
	defer resumePump()
	drained := listener.Drain(planner.token)
	if arrival != beforeSettlementRead {
		clock.advance(streamDrainBound)
		if fired := clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("the held stop fired %d totals read bounds, want one", fired)
		}
		resumeSettlement()
		testwait.Receive(t, "the stop to reach the selected final-frame boundary", settled)
		if sup.finals.seen(record.LaunchKey{Claim: planner.token, Generation: first + 3}) {
			t.Fatal("the fourth final was accepted before the settlement read")
		}
	}
	planner.mu.Lock()
	planner.read++
	totals := planner.totalsLocked()
	planner.mu.Unlock()
	planner.send(shimwire.ModelTotalsFinal{Totals: totals})
	if _, err := conn.GetState(testwait.Context(t)); err != nil {
		t.Fatalf("read a reply sent after the fourth launch's final: %v", err)
	}
	if !sup.finals.seen(record.LaunchKey{Claim: planner.token, Generation: first + 3}) {
		t.Fatal("the listener did not register the fourth final")
	}

	var generation int64
	var live bool
	var stored []int64
	if err := r.st.Pool().QueryRow(t.Context(), `select generation, locator is not null,
		array(select generation from claim_launches where claim = $1 and generation >= $2 and final is not null order by generation)
		from claims where token = $1`, string(planner.token), int64(first)).Scan(&generation, &live, &stored); err != nil {
		t.Fatal(err)
	}
	if generation != int64(first+3) || !live || !slices.Equal(stored, []int64{int64(first)}) {
		t.Fatalf("at settlement the current launch is %d, live %t, with stored finals %v, want live launch %d and only final %d",
			generation, live, stored, first+3, first)
	}
	if arrival != beforeSettlementRead {
		resumeCommit()
	} else {
		clock.advance(streamDrainBound)
		if fired := clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("the held stop fired %d totals read bounds, want one", fired)
		}
		resumeSettlement()
	}
	if err := testwait.Receive(t, "the stop committing with the pump held", stopped); err != nil {
		t.Fatal(err)
	}
	select {
	case <-drained:
		t.Fatal("the pump passed the marker ahead of the fourth final before the stop committed")
	default:
	}

	if arrival == afterFinalCutoff {
		var waiters int
		if err := r.st.Pool().QueryRow(t.Context(),
			`select count(*) from step_late_counts where issue = $1 and agent = $2`, r.key, string(planner.token)).Scan(&waiters); err != nil || waiters != 0 {
			t.Fatalf("a fourth final accepted after the cutoff left %d waiters (%v), want none", waiters, err)
		}
		return
	}

	var step string
	var awaits []int64
	wantAwaits := []int64{int64(first + 1), int64(first + 2), int64(first + 3)}
	if err := r.st.Pool().QueryRow(t.Context(), `select id, awaits from step_late_counts where issue = $1 and agent = $2`,
		r.key, string(planner.token)).Scan(&step, &awaits); err != nil || !slices.Equal(awaits, wantAwaits) {
		t.Fatalf("the stopped step awaits %v (%v), want all three uncommitted finals %v", awaits, err, wantAwaits)
	}
	resumePump()
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the two superseded finals to remain pending", func() bool {
		var pending []int64
		err := r.st.Pool().QueryRow(t.Context(), `select awaits from step_late_counts where id = $1`, step).Scan(&pending)
		return err == nil && slices.Equal(pending, wantAwaits[:2])
	})
	keepThird()
	keepSecond()
	r.waitStepsOf(r.key, "the stopped step to count the three delayed finals", func(read stepRecordsRead) error {
		got := read.find("step", 1, 1)
		if got.ID != step || got.Result != "stopped" || !sameAnswers(got.Answers, answerList(answerOf(stepRecordsModel, 4))) {
			return fmt.Errorf("the planning step %s ended as %s with answers %s, want stopped step %s with four calls",
				got.ID, got.Result, answersText(got.Answers), step)
		}
		return nil
	})
}

func TestABootEnablesStreamPasses(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	r.boot()
	sup := r.supervisor()
	if !sup.pumping.Load() {
		t.Fatal("the daemon served without marking its stream pump running")
	}
	select {
	case <-sup.streamPassed():
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon marked its stream pump running, but it did not answer a pass mark within 5 seconds")
	}
}

func TestATotalsReadEndsAtItsBoundWhileItsAgentsWriterIsHeld(t *testing.T) {
	t.Parallel()
	t.Run("the completion answers once the read's bound fires", func(t *testing.T) {
		proof := newLiveProofOn(t, workflowNATS(t))
		proof.cfg.WorkerRPCTimeout = time.Hour
		r := newStepRecordsRigWith(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1)
		clock := holdReadClock(r)
		planner := r.worker(claim.RolePlanner)
		planner.take()
		planner.holdTheSocket()
		r.built.mu.Lock()
		conn, ok := r.built.conns.Conn(planner.token)
		r.built.mu.Unlock()
		if !ok {
			t.Fatalf("the daemon holds no connection of %s", planner.token)
		}
		asked, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		_, err := conn.GetState(asked)
		cancel()
		if err != nil {
			t.Fatalf("get_state on the connection of %s: %v", planner.token, err)
		}
		send := runtime.NewSend("held-writer-" + randomSuffix(t)[:6])
		message := strings.Repeat("x", shimwire.MaxFrameBytes-4096)
		if size, err := shimwire.FrameLen(shimwire.Prompt{ID: send.ID, DeliveryID: send.Delivery, Message: message}); err != nil || size >= shimwire.MaxFrameBytes {
			t.Fatalf("the prompt's frame is %d bytes (%v), want one under the limit of %d", size, err, shimwire.MaxFrameBytes)
		}
		ctx := t.Context()
		go func() { _ = conn.Prompt(ctx, send, message) }()
		planner.mu.Lock()
		held := planner.held
		planner.mu.Unlock()
		select {
		case <-held:
		case <-time.After(stepRecordsWait):
			t.Fatalf("the shim of %s never read the head of the prompt within %s", planner.token, stepRecordsWait)
		}
		completeAtTheBound(r, clock, planner, "plan", plannedRound, "the daemon's writer to the planner was held behind a prompt the planner does not read")
		if read := r.waitEmptyRead(planner.token, "no answer within the bound"); read.Waited != streamDrainBound {
			t.Fatalf("the read of %s behind the held writer waited %s on the held clock, want exactly the bound, %s", planner.token, read.Waited, streamDrainBound)
		}
		r.waitSteps("the end of planning past the held writer", func(read stepRecordsRead) error {
			switch got := read.find("step", 1, 1); {
			case got.ID == "" || got.EndedAt == nil || got.Result != "passed":
				return fmt.Errorf("planning reads %+v, want it ended passed", got)
			case got.Answers != nil || got.Model != stepRecordsModel:
				return fmt.Errorf("planning names answers %s and model %q, want null and %s", answersText(got.Answers), got.Model, stepRecordsModel)
			}
			return nil
		})
	})
}

func TestTheReasonOfAReadThatGaveNoTotals(t *testing.T) {
	t.Parallel()
	cut := func(cause error) error { return fmt.Errorf("%w: the write was cut: %w", stream.ErrClosed, cause) }
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"a shim that does not count", fmt.Errorf("worker-stream: model_totals: %w", stream.ErrNoModelTotals), "the shim does not count"},
		{"a refusal", &stream.RefusedError{Command: "model_totals", Reason: "16 reads already wait for the harness"}, "refused: 16 reads already wait for the harness"},
		{"a connection that closed", fmt.Errorf("%w: EOF", stream.ErrClosed), "no connection"},
		{"the bound", errTotalsBound, "no answer within the bound"},
		{"a write the bound cut", cut(errTotalsBound), "no answer within the bound"},
		{"a write the fact's context cut", cut(context.Canceled), "no answer within the bound"},
		{"a write past the fact's deadline", cut(context.DeadlineExceeded), "no answer within the bound"},
		{"any other failure", errors.New("decode the answer: unexpected EOF"), "refused: decode the answer: unexpected EOF"},
	} {
		if got := totalsFailure(tc.err); got != tc.want {
			t.Errorf("%s: totalsFailure(%v) = %q, want %q", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestAFactWaitsForItsAgentsFinalTotalsWithinOneBound(t *testing.T) {
	t.Parallel()
	ended := record.LaunchKey{Claim: totalsPlanner, Generation: 1}
	live := record.LaunchKey{Claim: totalsPlanner, Generation: 2}
	t.Run("one bound covers a write under way and a read", func(t *testing.T) {
		read := make(chan struct{})
		walk := newTotalsWalk(t, func(ctx context.Context) (runtime.LaunchTotals, error) {
			close(read)
			<-ctx.Done()
			return runtime.LaunchTotals{}, context.Cause(ctx)
		})
		t.Cleanup(walk.sup.finals.begin(ended))
		returned := walk.reads()
		testwait.Receive(t, "the planner's read", read)
		if !testwait.Holds(5*time.Second, time.Millisecond, func() bool { return readBoundsArmed(walk.clock) == 1 }) {
			t.Fatalf("%d bounds armed while the fact waits for the write and the read, want one", readBoundsArmed(walk.clock))
		}
		walk.clock.advance(streamDrainBound)
		if fired := walk.clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("firing the bound ran %d timers, want the fact's one", fired)
		}
		testwait.Receive(t, "the fact's read after its bound fired", returned)
		if _, total := walk.clock.armed(streamDrainBound); total != 1 {
			t.Fatalf("the fact armed %d bounds in all, want one for the wait and the read together", total)
		}
		if lines := linesOf(t, walk.logs, finalsWaitLine); len(lines) != 1 || lines[0]["generation"] != float64(1) || lines[0]["waited"] != float64(streamDrainBound) {
			t.Fatalf("the write the bound left under way logged %v, want one line of generation 1 that waited %s", lines, streamDrainBound)
		}
		if line := walk.noTotals(t); line["reason"] != "no answer within the bound" || line["waited"] != float64(streamDrainBound) {
			t.Fatalf("the read the bound ended logged %v, want no answer within the bound after %s", line, streamDrainBound)
		}
	})
	refused := func(context.Context) (runtime.LaunchTotals, error) {
		return runtime.LaunchTotals{}, &stream.RefusedError{Claim: totalsPlanner, Command: shimwire.TypeModelTotals, Reason: shimwire.ModelTotalsExited}
	}
	t.Run("a read refused as the harness exited waits for the final totals that follow", func(t *testing.T) {
		walk := newTotalsWalk(t, refused)
		waiting := walk.waits()
		returned := walk.reads()
		testwait.Receive(t, "the fact's wait for the final totals", waiting)
		select {
		case <-returned:
			t.Fatal("the fact went on before the final totals that follow its refused read were kept")
		default:
		}
		walk.sup.finals.begin(live)()
		testwait.Receive(t, "the fact's read once the final totals were kept", returned)
		walk.unbounded(t)
	})
	t.Run("a read refused after the final totals were kept goes on at once", func(t *testing.T) {
		walk := newTotalsWalk(t, refused)
		walk.sup.finals.begin(live)()
		testwait.Receive(t, "the fact's read", walk.reads())
		walk.unbounded(t)
	})
	t.Run("a launch with no connection waits for the final totals the stream read", func(t *testing.T) {
		walk := newTotalsWalk(t, nil)
		asked, passed := make(chan struct{}), make(chan struct{})
		walk.sup.streamPassed = func() <-chan struct{} {
			close(asked)
			return passed
		}
		waiting := walk.waits()
		returned := walk.reads()
		testwait.Receive(t, "the fact's ask for the stream's mark", asked)
		end := walk.sup.finals.begin(live)
		close(passed)
		testwait.Receive(t, "the fact's wait for the final totals", waiting)
		select {
		case <-returned:
			t.Fatal("the fact went on before the final totals the stream read were kept")
		default:
		}
		end()
		testwait.Receive(t, "the fact's read once the final totals were kept", returned)
		walk.unbounded(t)
	})
	t.Run("a launch with no connection and no final totals goes on once the stream passed", func(t *testing.T) {
		walk := newTotalsWalk(t, nil)
		passed := make(chan struct{})
		walk.sup.streamPassed = func() <-chan struct{} { return passed }
		returned := walk.reads()
		close(passed)
		testwait.Receive(t, "the fact's read", returned)
		walk.unbounded(t)
	})
	t.Run("a launch with no connection before the pump runs asks for no mark", func(t *testing.T) {
		walk := newTotalsWalk(t, nil)
		walk.sup.pumping.Store(false)
		asked, release := make(chan struct{}, 1), make(chan struct{})
		defer close(release)
		walk.sup.streamPassed = func() <-chan struct{} {
			asked <- struct{}{}
			return release
		}
		returned := walk.reads()
		select {
		case <-asked:
			t.Fatal("the fact asked for a pass mark before the pump runs, which nothing answers")
		case <-returned:
		case <-time.After(5 * time.Second):
			t.Fatal("the fact's read did not return within 5 seconds before the pump runs")
		}
		walk.unbounded(t)
	})
	t.Run("another claim's write holds nothing", func(t *testing.T) {
		walk := newTotalsWalk(t, func(context.Context) (runtime.LaunchTotals, error) {
			return runtime.LaunchTotals{Generation: 2}, nil
		})
		t.Cleanup(walk.sup.finals.begin(record.LaunchKey{Claim: "tester", Generation: 1}))
		testwait.Receive(t, "the fact's read while another claim's write is under way", walk.reads())
		walk.unbounded(t)
	})
}

func TestATotalsReadKeepsTheReplacementConnectionsGeneration(t *testing.T) {
	t.Parallel()
	walk := newTotalsWalk(t, nil)
	counts := []shimwire.ModelCount{{Model: stepRecordsModel, Calls: 1}}
	totals := shimwire.Totals{Read: 1, SetModel: stepRecordsModel, Counts: counts}
	reads, pending := readTotalsFromReplacement(t, walk, shimwire.ModelTotalsResult{OK: true, Totals: &totals}, nil)
	key := record.LaunchKey{Claim: totalsPlanner, Generation: 3}
	if got, ok := reads[key]; len(reads) != 1 || !ok || got.Totals.Read != 1 || !slices.Equal(got.Totals.Counts, counts) {
		t.Fatalf("totals read returned %#v, want one call keyed to the planner on launch 3", reads)
	}
	if len(pending) != 0 {
		t.Fatalf("the successful reply still awaited final totals for %v", pending)
	}
	walk.unbounded(t)
}

func TestAnExitingReplacementConnectionMarksItsOwnLaunch(t *testing.T) {
	t.Parallel()
	walk := newTotalsWalk(t, nil)
	reads, pending := readTotalsFromReplacement(t, walk, shimwire.ModelTotalsResult{Error: shimwire.ModelTotalsExited}, func() {
		testwait.Receive(t, "the sampler waiting for the exiting worker's final", walk.waits())
		walk.clock.advance(streamDrainBound)
		if fired := walk.clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("firing the read bound ran %d timers, want one", fired)
		}
	})
	key := record.LaunchKey{Claim: totalsPlanner, Generation: 3}
	if len(reads) != 0 || len(pending) != 1 || !pending[key] {
		t.Fatalf("the refused read returned %v and awaits %v, want only the final for %v", reads, pending, key)
	}
}

func readTotalsFromReplacement(t *testing.T, walk *totalsWalk, reply shimwire.ModelTotalsResult, afterReply func()) (workflow.FactReads, workflow.FactPendingFinals) {
	t.Helper()
	listener, err := stream.Listen(t.Context(), "tcp://127.0.0.1:0", func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		switch bootToken {
		case "first-launch":
			return totalsPlanner, 2, false, true, nil
		case "replacement-launch":
			return totalsPlanner, 3, false, true, nil
		default:
			return "", 0, false, false, nil
		}
	}, stream.Options{RPCTimeout: time.Second, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	old := dialHelloUntilAcked(t, listener.Addr(), shimwire.Hello2{BootToken: "first-launch", ModelTotals: true})
	if got := testwait.Receive(t, "the original worker registration", listener.Events()); got != (stream.Hello{Claim: totalsPlanner, Generation: 2}) {
		t.Fatalf("the original registration was %#v, want the planner on launch 2", got)
	}

	lookup, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	walk.sup.deps.Conns = totalsConnLookup(func(token claim.Token) (runtime.Conn, bool) {
		close(lookup)
		<-release
		return listener.Conn(token)
	})
	type result struct {
		reads   workflow.FactReads
		pending workflow.FactPendingFinals
	}
	sampled := make(chan result, 1)
	go func() {
		reads, pending := walk.w.readTotals(t.Context(), []claim.Token{totalsPlanner})
		sampled <- result{reads, pending}
	}()

	testwait.Receive(t, "the totals reader reaching the connection lookup", lookup)
	if err := old.conn.Close(); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the original worker disconnecting", listener.Events()); got != (stream.Closed{Claim: totalsPlanner}) {
		t.Fatalf("the listener reported %#v, want the original planner disconnect", got)
	}
	replacement := dialHelloUntilAcked(t, listener.Addr(), shimwire.Hello2{BootToken: "replacement-launch", ModelTotals: true})
	if got := testwait.Receive(t, "the replacement worker registration", listener.Events()); got != (stream.Hello{Claim: totalsPlanner, Generation: 3}) {
		t.Fatalf("the replacement registration was %#v, want the planner on launch 3", got)
	}

	resume()
	frame := replacement.next()
	read, ok := frame.(shimwire.ModelTotals)
	if !ok {
		t.Fatalf("the replacement received %#v, want a model totals request", frame)
	}
	reply.ID = read.ID
	replacement.send(reply)
	if afterReply != nil {
		afterReply()
	}
	got := testwait.Receive(t, "the replacement worker's totals result", sampled)
	return got.reads, got.pending
}

type totalsConnLookup func(claim.Token) (runtime.Conn, bool)

func (lookup totalsConnLookup) Conn(token claim.Token) (runtime.Conn, bool) {
	return lookup(token)
}

const totalsPlanner = claim.Token("planner")

type totalsWalk struct {
	t     *testing.T
	w     *workflowRuntime
	sup   *supervisor
	clock *heldClock
	logs  *syncBuffer
	began chan struct{}
}

func newTotalsWalk(t *testing.T, read func(context.Context) (runtime.LaunchTotals, error)) *totalsWalk {
	t.Helper()
	machine, err := supervise.NewMachine(context.Background(), supervise.Deps{Clock: &heldClock{}, Runtime: fake.NewRuntime(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 24, RefreshGate: supervise.NewRefreshGate(0)}, supervise.Claim{Token: totalsPlanner, Generation: 2, State: supervise.StateReady,
		Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: totalsPlanner, Incarnation: "4242:2", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}})
	if err != nil {
		t.Fatalf("build the planner's machine: %v", err)
	}
	sup := &supervisor{}
	sup.pumping.Store(true)
	sup.members.Store(totalsPlanner, &member{machine: machine})
	conns := totalsConns{}
	if read != nil {
		conns[totalsPlanner] = totalsConn{read: read}
	}
	sup.deps.Conns = conns
	walk := &totalsWalk{t: t, sup: sup, clock: &heldClock{}, logs: &syncBuffer{}, began: make(chan struct{}, 8)}
	walk.clock.advance(0)
	walk.w = &workflowRuntime{log: jsonLogger(walk.logs), totalsClock: walk.clock, finalsWaitBegan: func([]claim.Token) {
		select {
		case walk.began <- struct{}{}:
		default:
		}
	}}
	walk.w.outboxWake.Store(&outbox{supervisor: sup, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now})
	return walk
}

func (walk *totalsWalk) reads() <-chan struct{} {
	returned := make(chan struct{})
	go func() {
		walk.w.readTotals(walk.t.Context(), []claim.Token{totalsPlanner})
		close(returned)
	}()
	return returned
}

func (walk *totalsWalk) waits() <-chan struct{} { return walk.began }

func (walk *totalsWalk) unbounded(t *testing.T) {
	t.Helper()
	if live, _ := walk.clock.armed(streamDrainBound); live != 0 {
		t.Fatalf("%d bounds stay armed after the fact went on, want its own stopped", live)
	}
	if lines := linesOf(t, walk.logs, finalsWaitLine); len(lines) != 0 {
		t.Fatalf("a fact whose writes ended logged %v, want nothing", lines)
	}
}

func (walk *totalsWalk) noTotals(t *testing.T) map[string]any {
	t.Helper()
	lines := linesOf(t, walk.logs, noTotalsLine)
	if len(lines) != 1 {
		t.Fatalf("the fact logged %v of reads that gave no totals, want one", lines)
	}
	return lines[0]
}

type totalsConns map[claim.Token]runtime.Conn

func (c totalsConns) Conn(token claim.Token) (runtime.Conn, bool) {
	conn, ok := c[token]
	return conn, ok
}

type totalsConn struct {
	runtime.Conn
	read func(context.Context) (runtime.LaunchTotals, error)
}

func (c totalsConn) ModelTotals(ctx context.Context) (runtime.LaunchTotals, error) {
	return c.read(ctx)
}

func implementAgain(r *stepRecordsRig) *stepClaimant {
	r.t.Helper()
	r.plan()
	implementer := r.worker(claim.RoleImplementer)
	implementer.take()
	for range 4 {
		implementer.answer()
	}
	r.finish(implementer, "implement", implementedRound, phase.Testing)
	r.test()
	r.review("CHANGES_REQUESTED", phase.Implementing)
	five := []shimwire.ModelCount{{Model: stepRecordsModel, Calls: 5}}
	r.waitUsedRead("the read of the implementer's five calls that its second run's start used", func(line usedRead) bool {
		return line.Side == "start" && line.Claim == string(implementer.token) && line.Place == 2 && slices.Equal(line.Counts, five)
	})
	return implementer
}

func twoModelsAnswer(r *stepRecordsRig) *stepClaimant {
	r.t.Helper()
	planner := r.worker(claim.RolePlanner)
	planner.take()
	planner.answer()
	planner.answer()
	planner.model = stepRecordsModelB
	planner.answer()
	return planner
}

func twoModelsCounted(r *stepRecordsRig, planner *stepClaimant, result, endedBy string) {
	r.t.Helper()
	planning := r.waitModels(r.key, 1, 1, stepModels{result: result, setModel: stepRecordsModel,
		answers: answerList(answerOf(stepRecordsModel, 3), answerOf(stepRecordsModelB, 1)), model: stepRecordsModelB})
	end := r.waitUsedRead("the read of the planner that the end of "+planning.ID+" used", func(line usedRead) bool {
		return line.Side == "end" && line.Claim == string(planner.token) && line.Step == planning.ID
	})
	want := []shimwire.ModelCount{{Model: stepRecordsModel, Calls: 3}, {Model: stepRecordsModelB, Calls: 1}}
	if end.EndedBy != endedBy || !slices.Equal(end.Counts, want) {
		r.t.Fatalf("the end of planning used the read %+v, want one ended by %s counting %v", end, endedBy, want)
	}
}

func holdReadClock(r *stepRecordsRig) *heldClock {
	clock := &heldClock{}
	r.readClock.use(clock)
	clock.advance(0)
	return clock
}

func stopTheTask(r *stepRecordsRig) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", api.TaskStopRequest{
		GrantID: r.worker(claim.RoleArchitect).grant(), Issue: r.key, Task: "default"}, false)
	if status != http.StatusOK {
		r.t.Fatalf("the architect's stop of %s's task default = %d %s, want 200", r.key, status, body)
	}
}

func completeAtTheBound(r *stepRecordsRig, clock *heldClock, c *stepClaimant, word string, req api.HandoffCompleteRequest, held string) {
	t := r.t
	t.Helper()
	req.Report = r.report(c.session, word)
	req.GrantID = c.grant()
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool { return readBoundsArmed(clock) == 0 }) {
		t.Fatalf("a bound of an earlier read stays armed before the %s's completion", c.role)
	}
	answered := postAside(r, "/legion/v1/handoff/complete", req)
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool { return readBoundsArmed(clock) > 0 }) {
		t.Fatalf("the %s's completion armed no bound for its read of the %s's calls within %s", c.role, c.role, stepRecordsWait)
	}
	select {
	case got := <-answered:
		t.Fatalf("the %s's completion answered %d %s (%v) before its read's bound fired, though %s", c.role, got.status, got.body, got.err, held)
	default:
	}
	clock.advance(streamDrainBound)
	if fired := clock.fire(streamDrainBound); fired == 0 {
		t.Fatalf("no bound of a read was armed when the walk fired it, though %s", held)
	}
	select {
	case got := <-answered:
		if got.err != nil || got.status != http.StatusOK {
			t.Fatalf("the %s's completion after its read's bound fired = %d %s (%v), want 200", c.role, got.status, got.body, got.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the %s's completion did not answer within 30 s after the read's bound fired, while %s", c.role, held)
	}
}

type asideAnswer struct {
	status int
	body   []byte
	err    error
}

func postAside(r *stepRecordsRig, path string, body any) <-chan asideAnswer {
	r.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, r.d.base+path, bytes.NewReader(encoded))
	if err != nil {
		r.t.Fatal(err)
	}
	client := &http.Client{Transport: r.d.transport, Timeout: stepRecordsWait}
	answered := make(chan asideAnswer, 1)
	go func() {
		response, err := client.Do(request)
		if err != nil {
			answered <- asideAnswer{err: err}
			return
		}
		defer response.Body.Close()
		read, err := io.ReadAll(response.Body)
		answered <- asideAnswer{status: response.StatusCode, body: read, err: err}
	}()
	return answered
}

func readBoundsArmed(clock *heldClock) int {
	live, _ := clock.armed(streamDrainBound)
	return live
}

func readOf(reads workflow.FactReads, token claim.Token) (record.LaunchKey, record.LaunchRead, bool) {
	for key, read := range reads {
		if key.Claim == token {
			return key, read, true
		}
	}
	return record.LaunchKey{}, record.LaunchRead{}, false
}

type stepModels struct {
	result, setModel string
	answers          *[]stepAnswerRead
	model            string
}

func (r *stepRecordsRig) waitModels(issue string, place, attempt int, want stepModels) stepRecordRead {
	r.t.Helper()
	return r.waitKindModels(issue, "step", place, attempt, want)
}

func (r *stepRecordsRig) waitKindModels(issue, kind string, place, attempt int, want stepModels) stepRecordRead {
	r.t.Helper()
	var found stepRecordRead
	r.waitStepsOf(issue, fmt.Sprintf("the models of %s %d attempt %d of %s", kind, place, attempt, issue), func(read stepRecordsRead) error {
		found = read.find(kind, place, attempt)
		return modelsHold(found, want)
	})
	return found
}

func modelsHold(got stepRecordRead, want stepModels) error {
	switch {
	case got.ID == "":
		return errors.New("the read holds no such record")
	case got.EndedAt == nil || got.Result != want.result:
		return fmt.Errorf("record %s ended %v with result %q, want it ended %s", got.ID, got.EndedAt, got.Result, want.result)
	case got.SetModel != want.setModel || got.Model != want.model || !sameAnswers(got.Answers, want.answers):
		return fmt.Errorf("record %s names set model %q, answers %s and model %q, want %q, %s and %q",
			got.ID, got.SetModel, answersText(got.Answers), got.Model, want.setModel, answersText(want.answers), want.model)
	}
	return nil
}

func sameAnswers(got, want *[]stepAnswerRead) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return slices.Equal(*got, *want)
}

func answersText(answers *[]stepAnswerRead) string {
	encoded, err := json.Marshal(answers)
	if err != nil {
		return fmt.Sprint(answers)
	}
	return string(encoded)
}

func answerList(answers ...stepAnswerRead) *[]stepAnswerRead {
	list := append([]stepAnswerRead{}, answers...)
	return &list
}

func answerOf(model string, calls int64) stepAnswerRead {
	return stepAnswerRead{Model: model, Calls: calls}
}

func (r *stepRecordsRig) waitUsedRead(what string, holds func(usedRead) bool) usedRead {
	r.t.Helper()
	var found usedRead
	waitRead(r, what, "the daemon's log", 50*time.Millisecond, func() ([]usedRead, error) { return r.usedReads(), nil }, func(lines []usedRead) error {
		i := slices.IndexFunc(lines, holds)
		if i < 0 {
			return fmt.Errorf("the reads its steps used are %+v", lines)
		}
		found = lines[i]
		return nil
	})
	return found
}

func (r *stepRecordsRig) waitEmptyRead(token claim.Token, reason string) emptyRead {
	r.t.Helper()
	var found emptyRead
	what := fmt.Sprintf("a read of %s that gave no totals for %q", token, reason)
	waitRead(r, what, "the daemon's log", 50*time.Millisecond, func() ([]emptyRead, error) { return r.emptyReads(), nil }, func(lines []emptyRead) error {
		i := slices.IndexFunc(lines, func(line emptyRead) bool { return line.Claim == string(token) && line.Reason == reason })
		if i < 0 {
			return fmt.Errorf("the reads that gave none are %+v", lines)
		}
		found = lines[i]
		return nil
	})
	return found
}
