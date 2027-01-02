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

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
	t.Run("a child's step stopped by a fact that reads only its root's agents", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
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
		r.personMoves(record.DoneStatus, "issue.closed")
		stopped := r.waitModels(child, 2, 1, stepModels{result: "stopped", setModel: stepRecordsModel, model: stepRecordsModel})
		r.waitUsedRead("the read of "+string(own)+" that the start of "+stopped.ID+" used", func(line usedRead) bool {
			return line.Side == "start" && line.Step == stopped.ID && line.Claim == string(own)
		})
		for _, line := range r.usedReads() {
			if line.Side == "end" && line.Step == stopped.ID {
				t.Fatalf("the end of %s, stopped by the root's done, used the read %+v, want none: that fact reads only the root's agents", stopped.ID, line)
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
		if state := r.d.claim(merger).State; state != string(supervise.StateLaunching) {
			t.Fatalf("%s is %s once the merge's record ended, want %s: the walk holds its Spawn", merger, state, supervise.StateLaunching)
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
		{"the reply bound", errTotalsReplyBound, "no answer within the reply bound"},
		{"the reply bound in a written request", fmt.Errorf("worker-stream: model_totals: %w", errTotalsReplyBound), "no answer within the reply bound"},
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

func TestAReadStopsWaitingForAnAgentsAnswerAtItsReplyBound(t *testing.T) {
	t.Parallel()
	type result struct {
		reads   workflow.FactReads
		pending workflow.FactPendingFinals
	}
	readAsync := func(walk *totalsWalk) <-chan result {
		done := make(chan result, 1)
		go func() {
			reads, pending := walk.w.readTotals(walk.t.Context(), []claim.Token{totalsPlanner})
			done <- result{reads, pending}
		}()
		return done
	}
	held := func(started chan<- struct{}) func(context.Context, func() context.Context) (runtime.LaunchTotals, error) {
		return func(write context.Context, replyWait func() context.Context) (runtime.LaunchTotals, error) {
			started <- struct{}{}
			reply := replyWait()
			<-reply.Done()
			if errors.Is(context.Cause(reply), errTotalsReplyBound) && write.Err() != nil {
				return runtime.LaunchTotals{}, errors.New("the write's context ended with the wait for the answer")
			}
			return runtime.LaunchTotals{}, context.Cause(reply)
		}
	}
	fireReply := func(t *testing.T, walk *totalsWalk) {
		t.Helper()
		if !testwait.Holds(5*time.Second, time.Millisecond, func() bool { live, _ := walk.clock.armed(totalsReplyBound); return live == 1 }) {
			live, _ := walk.clock.armed(totalsReplyBound)
			t.Fatalf("%d reply bounds armed while the read waits for its answer, want one", live)
		}
		walk.clock.advance(totalsReplyBound)
		if fired := walk.clock.fire(totalsReplyBound); fired != 1 {
			t.Fatalf("firing the reply bound ran %d timers, want one", fired)
		}
	}
	t.Run("a read of an agent in a turn with no answer gives no totals at the reply bound and keeps its write's bound", func(t *testing.T) {
		walk := newTotalsWalkIn(t, supervise.StateWorking, nil)
		started := make(chan struct{}, 1)
		walk.sup.deps.Conns = totalsConns{totalsPlanner: totalsConn{both: held(started)}}
		done := readAsync(walk)
		testwait.Receive(t, "the planner's read", started)
		fireReply(t, walk)
		got := testwait.Receive(t, "the fact's read once its reply bound fired", done)
		if _, read, ok := readOf(got.reads, totalsPlanner); ok {
			t.Fatalf("the read with no answer gave totals %+v, want none: an unanswered read is unknown, not zero", read)
		}
		if len(got.pending) != 0 {
			t.Fatalf("the read with no answer marked %+v on the way, want nothing: no answer does not prove the harness exited", got.pending)
		}
		if line := walk.noTotals(t); line["reason"] != "no answer within the reply bound" || line["waited"] != float64(totalsReplyBound) {
			t.Fatalf("the read the reply bound ended logged %v, want no answer within the reply bound after %s", line, totalsReplyBound)
		}
		if _, total := walk.clock.armed(streamDrainBound); total != 1 {
			t.Fatalf("the fact armed %d of its bounds, want one", total)
		}
		walk.unbounded(t)
	})
	t.Run("the reply bound starts once the write ends, so an exit told after a slow write still marks the final totals", func(t *testing.T) {
		walk := newTotalsWalkIn(t, supervise.StateWorking, nil)
		writing, written := make(chan struct{}), make(chan struct{})
		walk.sup.deps.Conns = totalsConns{totalsPlanner: totalsConn{both: func(write context.Context, replyWait func() context.Context) (runtime.LaunchTotals, error) {
			close(writing)
			select {
			case <-written:
			case <-write.Done():
				return runtime.LaunchTotals{}, context.Cause(write)
			}
			if reply := replyWait(); reply.Err() != nil {
				return runtime.LaunchTotals{}, context.Cause(reply)
			}
			return runtime.LaunchTotals{}, &stream.RefusedError{Claim: totalsPlanner, Command: shimwire.TypeModelTotals, Reason: shimwire.ModelTotalsExited}
		}}}
		waiting := walk.waits()
		done := readAsync(walk)
		testwait.Receive(t, "the planner's write", writing)
		if _, total := walk.clock.armed(totalsReplyBound); total != 0 {
			t.Fatalf("%d reply bounds armed while the read's write is under way, want none before the write ends", total)
		}
		close(written)
		testwait.Receive(t, "the fact's wait for the final totals the exit tells", waiting)
		if live, total := walk.clock.armed(totalsReplyBound); live != 0 || total != 1 {
			t.Fatalf("%d of %d reply bounds armed once the exit was told, want the one bound armed after the write and stopped", live, total)
		}
		walk.sup.finals.begin(liveFinalLaunch)()
		got := testwait.Receive(t, "the fact's read once the final totals were kept", done)
		if !got.pending[liveFinalLaunch] {
			t.Fatalf("the exit told after a slow write did not mark the live launch's final totals on the way: %+v", got.pending)
		}
		walk.unbounded(t)
	})
	t.Run("an agent not in a turn keeps the fact's bound for its answer", func(t *testing.T) {
		walk := newTotalsWalk(t, nil)
		started := make(chan struct{}, 1)
		walk.sup.deps.Conns = totalsConns{totalsPlanner: totalsConn{both: held(started)}}
		done := readAsync(walk)
		testwait.Receive(t, "the planner's read", started)
		fireReply(t, walk)
		select {
		case got := <-done:
			t.Fatalf("the fact went on at the reply bound with %+v, while an agent in no turn may yet tell its exit", got)
		case <-time.After(50 * time.Millisecond):
		}
		walk.clock.advance(streamDrainBound - totalsReplyBound)
		if fired := walk.clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("firing the fact's bound ran %d timers, want one", fired)
		}
		got := testwait.Receive(t, "the fact's read once its bound fired", done)
		if _, read, ok := readOf(got.reads, totalsPlanner); ok {
			t.Fatalf("the read with no answer gave totals %+v, want none", read)
		}
		if line := walk.noTotals(t); line["reason"] != "no answer within the bound" || line["waited"] != float64(streamDrainBound) {
			t.Fatalf("the read of an agent in no turn logged %v, want no answer within the bound after %s", line, streamDrainBound)
		}
		walk.unbounded(t)
	})
	t.Run("an exit an agent not in a turn tells after the reply bound still marks the final totals", func(t *testing.T) {
		walk := newTotalsWalk(t, nil)
		started, tell := make(chan struct{}, 1), make(chan struct{})
		walk.sup.deps.Conns = totalsConns{totalsPlanner: totalsConn{both: func(_ context.Context, replyWait func() context.Context) (runtime.LaunchTotals, error) {
			started <- struct{}{}
			reply := replyWait()
			select {
			case <-tell:
				return runtime.LaunchTotals{}, &stream.RefusedError{Claim: totalsPlanner, Command: shimwire.TypeModelTotals, Reason: shimwire.ModelTotalsExited}
			case <-reply.Done():
				return runtime.LaunchTotals{}, context.Cause(reply)
			}
		}}}
		waiting := walk.waits()
		done := readAsync(walk)
		testwait.Receive(t, "the planner's read", started)
		fireReply(t, walk)
		close(tell)
		testwait.Receive(t, "the fact's wait for the final totals the late exit tells", waiting)
		walk.sup.finals.begin(liveFinalLaunch)()
		got := testwait.Receive(t, "the fact's read once the final totals were kept", done)
		if !got.pending[liveFinalLaunch] {
			t.Fatalf("the exit told after the reply bound did not mark the live launch's final totals on the way: %+v", got.pending)
		}
		walk.unbounded(t)
	})
	t.Run("an answer within the reply bound is kept", func(t *testing.T) {
		walk := newTotalsWalk(t, func(context.Context) (runtime.LaunchTotals, error) {
			return runtime.LaunchTotals{Generation: 2, Totals: shimwire.Totals{Read: 3, SetModel: stepRecordsModel,
				Counts: []shimwire.ModelCount{{Model: stepRecordsModel, Calls: 2}}}}, nil
		})
		got := testwait.Receive(t, "the fact's read of an agent that answered", readAsync(walk))
		key, read, ok := readOf(got.reads, totalsPlanner)
		if !ok || key.Generation != 2 || read.Totals.Read != 3 || len(read.Totals.Counts) != 1 || read.Totals.Counts[0].Calls != 2 {
			t.Fatalf("the answered read gave %+v at %+v (%t), want read 3 of generation 2 with two calls", read, key, ok)
		}
		if lines := linesOf(t, walk.logs, noTotalsLine); len(lines) != 0 {
			t.Fatalf("the answered read logged %v, want nothing", lines)
		}
		if live, total := walk.clock.armed(totalsReplyBound); live != 0 || total != 1 {
			t.Fatalf("%d of %d reply bounds stay armed after the answer, want the one bound stopped", live, total)
		}
		walk.unbounded(t)
	})
	t.Run("final totals under way still wait for the fact's bound", func(t *testing.T) {
		walk := newTotalsWalkIn(t, supervise.StateWorking, nil)
		started := make(chan struct{}, 1)
		walk.sup.deps.Conns = totalsConns{totalsPlanner: totalsConn{both: held(started)}}
		ended := record.LaunchKey{Claim: totalsPlanner, Generation: 1}
		t.Cleanup(walk.sup.finals.begin(ended))
		waiting := walk.waits()
		done := readAsync(walk)
		testwait.Receive(t, "the planner's read", started)
		testwait.Receive(t, "the fact's wait for the final totals under way", waiting)
		fireReply(t, walk)
		select {
		case got := <-done:
			t.Fatalf("the fact went on at the reply bound with %+v, before the final totals under way were kept or its bound fired", got)
		case <-time.After(50 * time.Millisecond):
		}
		walk.clock.advance(streamDrainBound - totalsReplyBound)
		if fired := walk.clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("firing the fact's bound ran %d timers, want one", fired)
		}
		got := testwait.Receive(t, "the fact's read once its bound fired", done)
		if !got.pending[ended] {
			t.Fatalf("the final totals under way were not marked on the way: %+v", got.pending)
		}
		if lines := linesOf(t, walk.logs, finalsWaitLine); len(lines) != 1 || lines[0]["generation"] != float64(1) || lines[0]["waited"] != float64(streamDrainBound) {
			t.Fatalf("the final totals the bound left under way logged %v, want one line of generation 1 that waited %s", lines, streamDrainBound)
		}
		if line := walk.noTotals(t); line["reason"] != "no answer within the reply bound" || line["waited"] != float64(totalsReplyBound) {
			t.Fatalf("the read the reply bound ended logged %v, want no answer within the reply bound after %s", line, totalsReplyBound)
		}
	})
}

func TestOnlyALiveAgentInATurnThatIsNotBeingStoppedHasItsReadCutAtTheReplyBound(t *testing.T) {
	t.Parallel()
	working := func(change func(*supervise.ClaimView)) supervise.ClaimView {
		v := supervise.ClaimView{Claim: supervise.Claim{Token: totalsPlanner, Generation: 2, State: supervise.StateWorking,
			Locator: &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: totalsPlanner, Incarnation: "4242:2",
				Sandbox: &runtime.SandboxLocator{PodUID: "pod-1"}}}}
		if change != nil {
			change(&v)
		}
		return v
	}
	ending := endingPods{"pod-1": true}
	for _, row := range []struct {
		name string
		view supervise.ClaimView
		pods runtime.PodEndIntent
		cuts bool
	}{
		{name: "in a turn", view: working(nil), cuts: true},
		{name: "in a turn, with a runtime that ends no pod", view: working(nil), pods: endingPods{}, cuts: true},
		{name: "in a turn, while another pod is ended", view: working(nil), pods: endingPods{"pod-2": true}, cuts: true},
		{name: "in a turn in a tmux pane", view: working(func(v *supervise.ClaimView) {
			v.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: totalsPlanner, Incarnation: "4242:2", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
		}), pods: ending, cuts: true},
		{name: "compacting", view: working(func(v *supervise.ClaimView) { v.Compacting = true }), cuts: true},
		{name: "an earlier process ended", view: working(func(v *supervise.ClaimView) { v.ProcessEnded = supervise.EndedProcess{Generation: 1} }), cuts: true},
		{name: "its pod is being ended", view: working(nil), pods: ending},
		{name: "its process is being stopped", view: working(func(v *supervise.ClaimView) { v.Stopping = true })},
		{name: "a stop is owed", view: working(func(v *supervise.ClaimView) { v.OwedStops = []supervise.PauseStop{{Pause: 1}} })},
		{name: "its pod is being replaced", view: working(func(v *supervise.ClaimView) {
			v.PodReplacement = supervise.PodReplacementHold{Operation: "update", Incarnation: "4242:2", PodUID: "pod-1"}
		})},
		{name: "its process is gone", view: working(func(v *supervise.ClaimView) { v.ProcessGone = true })},
		{name: "its process ended", view: working(func(v *supervise.ClaimView) { v.ProcessEnded = supervise.EndedProcess{Generation: 2} })},
		{name: "ready", view: working(func(v *supervise.ClaimView) { v.State = supervise.StateReady })},
		{name: "idle", view: working(func(v *supervise.ClaimView) { v.State = supervise.StateIdle })},
		{name: "suspended", view: working(func(v *supervise.ClaimView) { v.State = supervise.StateSuspended })},
	} {
		if got := replyBoundCuts(row.view, row.pods); got != row.cuts {
			t.Errorf("an agent %s: the reply bound cuts its read %t, want %t", row.name, got, row.cuts)
		}
	}
}

type endingPods map[string]bool

func (p endingPods) MeansToEndPod(uid string) bool { return p[uid] }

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
	return newTotalsWalkIn(t, supervise.StateReady, read)
}

func newTotalsWalkIn(t *testing.T, state supervise.ClaimState, read func(context.Context) (runtime.LaunchTotals, error)) *totalsWalk {
	t.Helper()
	machine, err := supervise.NewMachine(context.Background(), supervise.Deps{Clock: &heldClock{}, Runtime: fake.NewRuntime(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 24}, supervise.Claim{Token: totalsPlanner, Generation: 2, State: state,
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
	both func(write context.Context, replyWait func() context.Context) (runtime.LaunchTotals, error)
}

func (c totalsConn) ModelTotals(write context.Context, replyWait func() context.Context) (runtime.LaunchTotals, error) {
	if c.both != nil {
		return c.both(write, replyWait)
	}
	return c.read(replyWait())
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
