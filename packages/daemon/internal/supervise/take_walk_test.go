package supervise

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

const takeWalkSteps = 24

func TestTakeLifecycleWalk(t *testing.T) {
	for seed := uint64(0); seed < 1024; seed++ {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) { walkTake(t, seed) })
	}
}

// Each kept seed is a walk (walkTake) that opens with the events its comment names, so the path
// that comment describes runs on every build. The negative control is a seed whose walk no longer
// opens with its prefix: it fails by name, since the walk's draws or the machine's answers have
// moved it off the path its comment names.
func TestTakeLifecycleWalkRegressionSeeds(t *testing.T) {
	for _, tc := range []struct {
		seed   uint64
		prefix []takeWalkEvent
	}{
		// A hello between tasks starts the next unseen value's wait.
		{1, []takeWalkEvent{walkRetireBeforeHello}},
		// A compaction ending after the push row retired clears askFirst.
		{24, []takeWalkEvent{walkCompactStart, walkRetireAndEnd, walkTurnStart, walkTakeTask}},
		// Only the death's take-back is undone; the retaken turn's later cut clears SentAgain.
		{29, []takeWalkEvent{walkReplace, walkTakeTask, walkTurnStart, walkTurnEnd, walkFalseDeathCut,
			walkTakeTask, walkTurnStart, walkTurnEnd, walkReportBound}},
		// Ending a compaction over a numbered row clears askFirst.
		{30, []takeWalkEvent{walkCompactStart, walkReplace, walkTakeTask, walkCompactEnd}},
		// A start during compaction clears the restore's question.
		{57, []takeWalkEvent{walkCompactStart, walkReplace, walkTurnStart}},
		// A close after the gone verdict does not cut the returned take.
		{68, []takeWalkEvent{walkReplace, walkTakeTask, walkCloseAfterDeath}},
		// After a restart during compaction, a start with no open turn is recorded.
		{90, []takeWalkEvent{walkCompactStart, walkReplace, walkTakeTask, walkRestart}},
		// A turn over a numbered row that ends under a compaction is written, so a restart during
		// that compaction reads no open turn (a streaming answer can also start that turn).
		{116, []takeWalkEvent{walkCompactStart, walkReplace, walkTakeTask, walkStreaming, walkTurnEnd, walkRestart}},
		// Boot replay keeps a typed out-of-memory cut, even after a late start frame.
		{193, []takeWalkEvent{walkTakeTask, walkRefuseOOMDeath, walkRestart, walkTurnStart, walkReplayDeath}},
		// A foreign turn ends under compaction after the take's report retires its row.
		// Restart must read the turn as closed even with no numbered row left.
		{283, []takeWalkEvent{walkCompactStart, walkReplace, walkTakeTask, walkCompactEnd, walkTakeTask,
			walkStreaming, walkTurnEnd, walkCompactStart, walkTurnStart, walkReport, walkTurnEnd, walkRestart}},
		// The held stop runs before a held suspension once the compaction ends.
		{433, []takeWalkEvent{walkReplace, walkTakeTask, walkCompactStart, walkCompactEnd, walkStreaming,
			walkTurnEnd, walkCompactStart, walkHeldStop}},
		// The suspension deadline can stop before the store accepts the owed finish.
		{473, []takeWalkEvent{walkTakeTask, walkTurnStart, walkTurnEnd, walkHeldDeadline}},
		// Model rule: a take whose turn ran is no longer guarded, so a later compaction runs.
		{490, []takeWalkEvent{walkReplace, walkTakeTask, walkCompactStart, walkTurnStart, walkFalseDeath,
			walkTurnEnd, walkCompactStart}},
		// Replacing the pod after a late start keeps the death's take-back uncut.
		{617, []takeWalkEvent{walkTakeTask, walkRefuseDeath, walkTurnStart, walkDisplacePod}},
		// A refused charge write holds the returned take across restart and continues past the running verdict.
		{618, []takeWalkEvent{walkTakeTask, walkRefuseCharge, walkRestart, walkRepeatTypedGone,
			walkRepeatUntypedGone, walkRunningVerdict, walkRealDeath}},
		// Model rule: a report finishes its task even when the compaction still has to end.
		{665, []takeWalkEvent{walkReplace, walkTakeTask, walkCompactStart, walkStreaming, walkTurnEnd, walkReport}},
		// A replacement after restart keeps the typed death's uncut record.
		{674, []takeWalkEvent{walkTakeTask, walkRefuseDeath, walkRestart, walkDisplacePod}},
		// The turn end clears the streaming admission even after the task's HTTP finish.
		{723, []takeWalkEvent{walkReplace, walkTakeTask, walkCompactStart, walkTurnStart, walkStreaming,
			walkTurnEnd, walkAnsweredReport}},
		// Boot replay preserves an untyped out-of-memory cut and its cause.
		{839, []takeWalkEvent{walkCompactStart, walkReplace, walkCompactEnd, walkTakeTask,
			walkRefuseOOMDeath, walkRestart, walkTurnStart, walkReplayDeath}},
		// A typed repeat gone report after a refused charge write keeps TookBack for the running verdict's retake.
		{999, []takeWalkEvent{walkTakeTask, walkRefuseCharge, walkRestart, walkRepeatTypedGone,
			walkRepeatUntypedGone, walkRunningVerdict, walkTakeTask}},
		// The running verdict lifts the hold after an untyped gone report followed by a typed one.
		{1160, []takeWalkEvent{walkTakeTask, walkRefuseCharge, walkRestart, walkRepeatUntypedGone,
			walkRepeatTypedGone, walkRunningVerdict}},
		// A streaming answer can start a turn after a false compaction death.
		{1290, []takeWalkEvent{walkTakeTask, walkCompactStart, walkFalseDeath, walkStreaming}},
		// A foreign turn between the running verdict and the accepted retake does not lose the retry sentence.
		{2771, []takeWalkEvent{walkTakeTask, walkRefuseCharge, walkRestart, walkRunningVerdict,
			walkTurnStart, walkTakeTask, walkTurnEnd, walkTakeTask}},
		// A running verdict without a repeat gone report puts the retry sentence on the next take.
		{3331, []takeWalkEvent{walkTakeTask, walkRefuseCharge, walkRestart, walkRunningVerdict, walkTakeTask}},
		// Model rule: an unanswered handoff a false death dropped refuses a second compaction of the retake before its bound.
		{4202, []takeWalkEvent{walkTakeTask, walkCompactStart, walkFalseDeath, walkTakeTask, walkCompactRefused}},
		// Boot replay does not turn a late start into a cut of the returned task.
		{8713, []takeWalkEvent{walkTakeTask, walkRefuseDeath, walkRestart, walkTurnStart, walkReplayDeath}},
		// Model rule: an untyped death over an idle process that ran a turn still records its end.
		{9797, []takeWalkEvent{walkTurnStart, walkStreaming, walkTakeTask, walkTurnEnd, walkTakeTask,
			walkRefuseDeath, walkDisplacePod}},
	} {
		t.Run(fmt.Sprintf("seed-%d", tc.seed), func(t *testing.T) {
			history := walkTake(t, tc.seed)
			if n := len(tc.prefix); len(history) < n || !slices.Equal(history[:n], tc.prefix) {
				t.Fatalf("events = %q, want prefix %q", history, tc.prefix)
			}
		})
	}
}

type takeWalkEvent string

const (
	walkRetireBeforeHello takeWalkEvent = "retire numbered task before hello"
	walkReplace           takeWalkEvent = "replace restored push row"
	walkRetireAndEnd      takeWalkEvent = "retire restored push row, end compaction, queue numbered task"
	walkCompactStart      takeWalkEvent = "start compaction"
	walkCompactRefused    takeWalkEvent = "start compaction refused while an unanswered dropped handoff may still run"
	walkCompactEnd        takeWalkEvent = "end compaction"
	walkRestart           takeWalkEvent = "restart the daemon"
	walkHeldStop          takeWalkEvent = "hold stop and suspension, report, end compaction"
	walkAnsweredReport    takeWalkEvent = "admit a foreign turn by answer, report, then end turn and compaction"
	walkHeldDeadline      takeWalkEvent = "refuse a report's finish, start compaction, suspend at deadline"
	walkFalseDeath        takeWalkEvent = "false death and running verdict"
	walkFalseDeathCut     takeWalkEvent = "successful take-back and running verdict"
	walkReportBound       takeWalkEvent = "missed report, false death and real death"
	walkRealDeath         takeWalkEvent = "real death"
	walkCloseAfterDeath   takeWalkEvent = "close the stream after a gone verdict, then retry relaunch"
	walkRefuseDeath       takeWalkEvent = "refuse relaunch after death"
	walkRefuseOOMDeath    takeWalkEvent = "refuse relaunch after an out-of-memory death"
	walkRefuseCharge      takeWalkEvent = "refuse the death charge write after a successful take-back"
	walkRepeatTypedGone   takeWalkEvent = "repeat the gone report with a typed cause"
	walkRepeatUntypedGone takeWalkEvent = "repeat the gone report without a typed cause"
	walkRunningVerdict    takeWalkEvent = "running verdict after the refused death charge"
	walkRetryDeath        takeWalkEvent = "retry the charged death after another gone report"
	walkReplayDeath       takeWalkEvent = "replay the charged death at boot"
	walkDisplacePod       takeWalkEvent = "replace the pod"
	walkTurnStart         takeWalkEvent = "turn start"
	walkStreaming         takeWalkEvent = "streaming answer after reconnect"
	walkTurnEnd           takeWalkEvent = "turn end"
	walkTakeTask          takeWalkEvent = "take"
	walkReport            takeWalkEvent = "report task turn"
)

// The walk tracks the host's turn and which text it ran, not the daemon's state or turn flags.
// An accepted take supplies the next turn's text; subsequent turns are the host's own.
// A turn can start before the daemon reads the handoff answer, or reach it first as a streaming
// answer if the start's frame was lost. A take sent while idle can arrive behind a foreign start.
func walkTake(t *testing.T, seed uint64) (history []takeWalkEvent) {
	rng := rand.New(rand.NewPCG(seed, 0))
	deathOrder := rand.New(rand.NewPCG(seed, 1))
	extraOrder := rand.New(rand.NewPCG(seed, 2))
	deathAftermath := rand.New(rand.NewPCG(seed, 3))
	handoffAnswer := rand.New(rand.NewPCG(seed, 4))
	h := newBareTakeHarness(t)
	h.manualTakes()
	withWaits(&h.deps)
	refused := &unansweredCheckLaunchStore{memStore: h.store}
	h.deps.Store = refused
	// The old push row is a restore fixture, not a prompt to send. Retire it before driving
	// turns and takes, but allow it to be retired while compaction still owns the claim.
	h.deps.DeliveryWaits = func(c Claim) error {
		if pendingNumber(c.Pending) == 0 {
			return errBoom
		}
		return nil
	}
	c := fixture(StateReady)
	c.PluginContract = testTakeContract
	c.Pending.Phase, c.Pending.Generation = phase.Implementing, 1
	restoredPush := rng.IntN(2) == 0
	pushed := restoredPush
	var number uint64
	if !pushed {
		c.TaskWritten, c.Pending.Number = 1, 1
		number = 1
	}
	h.restore(c)
	retiredBeforeHello := !pushed && extraOrder.IntN(4) == 0
	if retiredBeforeHello {
		history = append(history, walkRetireBeforeHello)
		retireFixturePhaseTask(h)
	}
	h.helloOf(true, false)
	if retiredBeforeHello {
		h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
		number = h.pending().Number
		wantUnseenTakeRewrite(t, h)
	} else if !pushed {
		h.answerAsk(false)
	}

	var continuation []takeWalkEvent
	var chargeAftermath []takeWalkEvent
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("seed %d, pushed restore %t, retired before hello %t, events: %v", seed, restoredPush, retiredBeforeHello, history)
		}
	})
	var (
		finish                     func(error, bool)
		running, sawTurn           bool
		droppedHandoff             bool
		compactOverTake            bool
		accepted, taskRan          bool
		endedTurns, reportSequence uint64
		lastAsked, atStart         TaskValue
		waitingDeath               *runtime.Observation
		restartedAfterDeath        bool
		lateStart                  bool
		deathCut                   bool
		sentAgain                  bool
	)
	check := func(e takeWalkEvent) {
		t.Helper()
		claim := h.claim()
		if finish != nil && !pushed {
			if stored := h.store.load(h.token).State; claim.State != StateWorking || stored != StateWorking {
				t.Fatalf("live compaction left memory %s and store %s, want both working", claim.State, stored)
			}
		}
		if running && claim.State != StateWorking {
			t.Fatalf("running turn left claim %s, want working", claim.State)
		}
		if !pushed && (sawTurn || e == walkCompactEnd) {
			h.m.mu.Lock()
			askFirst := h.m.askFirst
			h.m.mu.Unlock()
			if askFirst {
				t.Fatal("askFirst survived a seen turn or compaction end")
			}
		}
		if taskRan {
			if p := claim.Pending; p == nil || p.Number != number || !p.startRecorded() {
				t.Fatalf("task %d started, but its take's start was not recorded: %+v", number, p)
			}
		}
	}
	wantEnd := func(ended EndedWork, generation uint64) {
		t.Helper()
		if !ended.Died || ended.Generation != generation || ended.Turn != running || ended.TaskTurn != taskRan {
			t.Errorf("end record = %+v, want death of generation %d with Turn=%t and TaskTurn=%t", ended, generation, running, taskRan)
		}
	}
	death := func() RuntimeObservation {
		return RuntimeObservation{Observation: runtime.Observation{
			Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
			Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit},
		}}
	}
	checkDeath := func(death runtime.Observation, cut, letGo bool) {
		t.Helper()
		for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
			p, e := c.Pending, c.EndedWork
			if p == nil || p.Number != number || p.taken() {
				t.Fatalf("pending = %+v; want task %d back untaken", p, number)
			}
			if p.Interrupted != cut || e.TaskTurn != cut || p.OutOfMemory != (cut && death.OutOfMemory) {
				t.Fatalf("pending = %+v, end = %+v; want cut=%t and out of memory=%t", p, e, cut, cut && death.OutOfMemory)
			}
			// An untyped death that cut nothing records nothing, except over a process that ran a
			// turn and left no report of it: recordEnd then records the death untold, as for a push
			// row (an idle claim, endState).
			wantCause := cut || death.Cause.Kind != ""
			switch {
			case wantCause:
				if !e.Died || e.Cause != endDied(death) || e.Death != death.Cause.Kind {
					t.Errorf("end record = %+v; want the death's own cause %q", e, endDied(death))
				}
			case sawTurn:
				if !e.Tells() || !e.Died || e.Cause != endDied(death) || e.Death != "" || e.Turn || e.Reported {
					t.Errorf("end record = %+v; want an unreported death record with cause %q", e, endDied(death))
				}
			default:
				if e.Tells() {
					t.Errorf("end record = %+v; want no record for an untyped uncut death with no turn run", e)
				}
			}
			if (letGo && e.TookBack != "") || (!letGo && e.TookBack != p.ID) {
				t.Errorf("end = %+v; want the take-back of %q marked only until let-go", e, p.ID)
			}
		}
	}
	start := func(value TaskValue) {
		running, sawTurn, atStart = true, true, value
		taskRan = taskRan || accepted
	}
	check("")
	for step := 0; step < takeWalkSteps || waitingDeath != nil || len(chargeAftermath) != 0; step++ {
		if len(chargeAftermath) != 0 {
			i := deathAftermath.IntN(len(chargeAftermath))
			e := chargeAftermath[i]
			chargeAftermath = slices.Delete(chargeAftermath, i, i+1)
			history = append(history, e)
			h.advance(time.Nanosecond)
			switch e {
			case walkRestart:
				h.restart()
				droppedHandoff = false
				h.helloOf(true, false)
				h.answerAsk(false)
				h.wantRefused(HoldProcessGone)
				chargeAftermath = []takeWalkEvent{walkRepeatTypedGone, walkRepeatUntypedGone, walkRunningVerdict}
			case walkRepeatTypedGone, walkRepeatUntypedGone:
				report := death()
				if e == walkRepeatUntypedGone {
					report.Observation.Cause.Kind = ""
				}
				refused.failing = true
				if err := h.handle(report); err == nil || !h.store.load(h.token).DeathCharged {
					t.Fatalf("repeated gone report returned %v; want a charged death whose relaunch was refused", err)
				}
				h.wantRefused(HoldProcessGone)
			case walkRunningVerdict:
				refused.failing = false
				h.observe(runtime.Alive)
				h.m.mu.Lock()
				hold := h.m.claimHold()
				h.m.mu.Unlock()
				if hold == HoldProcessGone {
					t.Fatal("running verdict left the returned task held for a gone process")
				}
				// The returned task must carry the note at its next accepted take,
				// even if the worker does other work first.
				sentAgain = true
				chargeAftermath = nil
			}
			continue
		}
		if waitingDeath != nil {
			events := []takeWalkEvent{walkDisplacePod}
			if restartedAfterDeath {
				events = append(events, walkReplayDeath)
			} else {
				events = append(events, walkRetryDeath, walkRestart)
			}
			if !lateStart {
				events = append(events, walkTurnStart)
			}
			e := events[deathAftermath.IntN(len(events))]
			history = append(history, e)
			h.advance(time.Nanosecond)
			switch e {
			case walkRestart:
				h.restart()
				restartedAfterDeath = true
				if !lateStart {
					h.wantRefused(HoldProcessGone)
				}
			case walkTurnStart:
				lateStart = true
				h.must(StreamTurnStart{Claim: h.token})
			case walkRetryDeath, walkReplayDeath, walkDisplacePod:
				refused.failing = false
				switch e {
				case walkDisplacePod:
					h.observeDisplaced(runtime.Gone)
				case walkRetryDeath:
					report := *waitingDeath
					report.At = h.clock.Now()
					h.must(RuntimeObservation{Observation: report})
				case walkReplayDeath:
					h.must(RecordedDeath{Claim: h.token, Generation: h.generation()})
				}
				h.wantState(StateLaunching)
				checkDeath(*waitingDeath, deathCut, true)
				return
			}
			if !h.claim().DeathCharged {
				t.Fatalf("after %q, want the death charge to stand", e)
			}
			checkDeath(*waitingDeath, deathCut, false)
			continue
		}
		value, offered := h.taskValues().value(h.token)
		var events []takeWalkEvent
		if pushed {
			events = append(events, walkReplace)
		} else {
			events = append(events, walkRealDeath)
			if running {
				events = append(events, walkTurnEnd)
			} else {
				events = append(events, walkTurnStart)
			}
			events = append(events, walkStreaming)
			if number != 0 && !accepted && offered && value != lastAsked && (!running || value == atStart) {
				events = append(events, walkTakeTask)
			}
			if reportSequence != 0 {
				events = append(events, walkReport)
			}
			if finish != nil && accepted {
				events = append(events, walkFalseDeath)
			}
		}
		switch {
		case finish != nil && !pushed:
			events = append(events, walkCompactEnd)
		case finish == nil && !running:
			events = append(events, walkCompactStart)
		}
		e := events[rng.IntN(len(events))]
		// An idle take whose report is due can be taken back by the report bound or by
		// a death that a running verdict overturns.
		if len(continuation) != 0 {
			e, continuation = continuation[0], continuation[1:]
		} else if e == walkRealDeath && !running && finish == nil && h.armed(TimerReport) {
			switch deathOrder.IntN(3) {
			case 0:
				e = walkReportBound
			case 1:
				e = walkFalseDeathCut
			}
		}
		switch {
		case e == walkReplace && finish != nil && extraOrder.IntN(4) == 0:
			e = walkRetireAndEnd
		case e == walkCompactEnd && !pushed && !running && number != 0 && (!accepted || taskRan) && extraOrder.IntN(8) == 0:
			e = walkRestart
		case e == walkCompactStart && reportSequence != 0 && extraOrder.IntN(8) == 0:
			e = walkHeldDeadline
		case e == walkRealDeath && accepted && !running && !taskRan && finish == nil && deathOrder.IntN(2) == 0:
			e = walkCloseAfterDeath
		case e == walkReport && finish != nil && !running:
			switch extraOrder.IntN(4) {
			case 0, 1:
				e = walkHeldStop
			case 2:
				e = walkAnsweredReport
			}
		}
		if e == walkCloseAfterDeath && deathAftermath.IntN(2) == 0 {
			e = walkRefuseDeath
			switch deathAftermath.IntN(4) {
			case 0, 2:
				e = walkRefuseOOMDeath
			case 1:
				if h.state() == StateReady {
					e = walkRefuseCharge
				}
			}
		} else if e == walkRealDeath && finish == nil && deathAftermath.IntN(4) == 0 {
			e = walkDisplacePod
		}
		history = append(history, e)
		h.advance(time.Nanosecond)
		switch e {
		case walkReplace:
			replaceRestoredPushRow(h)
			number, pushed = h.pending().Number, false
		case walkRetireAndEnd:
			retireFixturePhaseTask(h)
			pushed = false
			finish(nil, true)
			check(walkCompactEnd)
			h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
			number = h.pending().Number
			continuation = []takeWalkEvent{walkTurnStart, walkTakeTask}
		case walkCompactStart:
			// A compaction that starts over an accepted take awaiting its turn guards that take
			// until its handoff answers (compactStart, protectTake). A false death that drops that
			// compaction without an answer leaves the guard, and while the same take awaits its turn
			// again, Machine.Compact refuses a second one before the guard's bound passes. The
			// running verdict after a false death gives the claim back out of working where no turn
			// runs (walkFalseDeath), so a compaction asked for right after it starts, or the guard
			// refuses it where the retake awaits its turn.
			wantRefused := droppedHandoff && accepted && !taskRan
			h.m.mu.Lock()
			protected := h.m.protectedRecovery()
			h.m.mu.Unlock()
			if protected != wantRefused {
				t.Fatalf("handoff guard stands=%t, want %t (dropped handoff %t, take awaits its turn %t)",
					protected, wantRefused, droppedHandoff, accepted && !taskRan)
			}
			if wantRefused {
				before := len(h.conn.Compactions())
				if err := h.m.Compact(h.ctx, testCompactInstructions); !errors.Is(err, ErrCompactNotTaken) {
					t.Fatalf("second compaction while dropped handoff stands answered %v, want %v", err, ErrCompactNotTaken)
				}
				h.m.mu.Lock()
				compacting := h.m.compacting != nil
				h.m.mu.Unlock()
				if compacting || len(h.conn.Compactions()) != before {
					t.Fatalf("refused compaction left compacting=%t, compactions=%d (was %d)", compacting, len(h.conn.Compactions()), before)
				}
				e = walkCompactRefused
				history[len(history)-1] = e
				break
			}
			compactOverTake = accepted && !taskRan
			compactCtx, cancelCompact := context.WithCancel(h.ctx)
			release := h.conn.HoldCompact()
			compacted := make(chan error, 1)
			go func() { compacted <- h.m.Compact(compactCtx, testCompactInstructions) }()
			waitForCompacting(t, h.harness)
			t.Cleanup(func() { cancelCompact(); release() })
			finish = func(want error, answered bool) {
				t.Helper()
				if !answered {
					cancelCompact()
				} else {
					release()
				}
				if err := <-compacted; !errors.Is(err, want) {
					t.Fatalf("compaction answered %v, want %v", err, want)
				}
				if !answered {
					release()
				}
				if answered {
					// An answered handoff ends the guard (compactEnded or fence).
					droppedHandoff = false
				}
				finish = nil
			}
		case walkCompactEnd:
			finish(nil, true)
		case walkRestart:
			// The old handoff's answer goes to the old machine. Inspect the new machine
			// before cleanup releases that answer to the harness's shared store.
			finishOld := finish
			t.Cleanup(func() { finishOld(nil, true) })
			h.restart()
			wantStartAfterCompactionRestart(t, h)
			return
		case walkHeldStop:
			kept := h.locator()
			if err := h.handle(operatorStopOf(h.token)); !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("stop answered %v, want it held for the report", err)
			}
			holdsTakeSuspension(h)
			h.reportOf(reportSequence, number)
			h.wantFinishedTask(number)
			accepted, taskRan = false, false
			check(e)
			finish(ErrCompactSuspended, true)
			h.wantStoppedFrom(kept)
			check(walkCompactEnd)
			return
		case walkAnsweredReport:
			h.reconnectLater()
			h.helloOf(false, true)
			h.answerAsk(true)
			running = true
			h.reportOf(reportSequence, number)
			h.wantFinishedTask(number)
			accepted, taskRan = false, false
			check(e)
			h.conn.SetStreaming(false)
			wantTurnEndClearsAnswerAdmission(t, h)
			running = false
			finish(nil, true)
			check(walkCompactEnd)
			wantNextTakeStartsDuringCompaction(t, h)
			return
		case walkHeldDeadline:
			h.store.fail("RetireDelivery", errBoom)
			if err := h.handleQuiet(RequestTurnOutcome{Claim: h.token, Generation: h.generation(),
				Sequence: reportSequence, Task: number}); !errors.Is(err, errBoom) {
				t.Fatalf("report answered %v, want the finish's refused write", err)
			}
			wantDeadlineSuspendsWithOwedFinish(t, h, number)
			return
		case walkFalseDeath:
			// A failed take-back keeps the original take. A successful uncut one
			// returns it and the running verdict asks the worker to take it again.
			unavailable := brokenConnection()
			if running || taskRan {
				h.store.fail("PutDelivery", unavailable)
			}
			refused.failing = true
			locator, generation := h.locator(), h.generation()
			err := h.handle(death())
			if running || taskRan {
				if !errors.Is(err, unavailable) {
					t.Fatalf("first death = %v, want the take-back write failure", err)
				}
			} else if err == nil {
				t.Fatal("the lifecycle check did not refuse the relaunch")
			}
			wantEnd(h.claim().EndedWork, generation)
			answered := handoffAnswer.IntN(2) == 0
			finish(ErrCompactProcessGone, answered)
			h.store.fail("PutDelivery", nil)
			refused.failing = false
			h.conn.SetStreaming(running)
			h.observe(runtime.Alive)
			c := h.claim()
			if c.ProcessGone || c.Locator == nil || *c.Locator != locator || c.EndedWork.Died {
				t.Fatalf("running verdict did not give back the original process: gone=%t locator=%+v end=%+v", c.ProcessGone, c.Locator, c.EndedWork)
			}
			if p := c.Pending; p == nil || p.Number != number || p.taken() != (running || taskRan) {
				t.Fatalf("running verdict left pending %+v; want task %d retained only if its take-back failed", p, number)
			}
			// The running verdict gives the claim back from the dropped compaction with the end kept
			// on it (returnDroppedCompaction, compactionOver): out of working, where a compaction can
			// start again or the dropped handoff's guard refuses it (walkCompactStart), unless a turn
			// started under the compaction still runs.
			if c.Compacting || (c.State == StateWorking) != running {
				t.Fatalf("running verdict left the claim %s with compacting=%t; want the compaction given back and the claim working only for a running turn (%t)",
					c.State, c.Compacting, running)
			}
			if !running && !taskRan {
				accepted, sentAgain = false, true
			}
			if !answered {
				droppedHandoff = droppedHandoff || compactOverTake
			}
		case walkFalseDeathCut:
			refused.failing = true
			if err := h.handle(death()); err == nil {
				t.Fatal("the lifecycle check did not refuse the relaunch")
			}
			id := h.pending().ID
			if end := h.store.load(h.token).EndedWork; end.TookBack != id {
				t.Fatalf("stored death = %+v; want a take-back of %q", end, id)
			}
			checkDeath(death().Observation, true, false)
			h.wantRefused(HoldProcessGone)
			h.observe(runtime.Alive)
			refused.failing = false
			if c := h.claim(); c.EndedWork.TookBack != "" || c.EndedWork.SentAgain != id || c.Pending.Interrupted {
				t.Fatalf("after the running verdict, end = %+v, pending = %+v; want a retake without a cut note", c.EndedWork, c.Pending)
			}
			accepted, taskRan, reportSequence = false, false, 0
			sentAgain = true
			// The same worker runs the retake, but its report is lost.
			continuation = []takeWalkEvent{walkTakeTask, walkTurnStart, walkTurnEnd, walkReportBound}
		case walkReportBound:
			h.advance(turnStartBound)
			h.wantTakenBackWithItsNote(number)
			refused.failing = true
			if err := h.handle(death()); err == nil {
				t.Fatal("the lifecycle check did not refuse the relaunch")
			}
			h.observe(runtime.Alive)
			refused.failing = false
			for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
				if !c.Pending.Interrupted || c.EndedWork.SentAgain != "" {
					t.Fatalf("the missed report's cut did not survive: pending = %+v, end = %+v", c.Pending, c.EndedWork)
				}
			}
			generation := h.generation()
			h.must(death())
			for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
				wantEnd(c.EndedWork, generation)
			}
			return
		case walkDisplacePod:
			h.observeDisplaced(runtime.Gone)
			h.wantState(StateLaunching)
			return
		case walkRefuseCharge:
			report := death()
			report.Observation.Cause.Kind = ""
			h.refuseDeathCharge(report)
			h.deps.Store, h.m.deps.Store = refused, refused
			checkDeath(report.Observation, false, false)
			h.advance(testProbe)
			h.wantRefused(HoldProcessGone)
			accepted = false
			chargeAftermath = []takeWalkEvent{walkRestart}
		case walkRefuseDeath, walkRefuseOOMDeath:
			report := death()
			report.Observation.Detail = "the worker stopped responding"
			report.Observation.OutOfMemory = e == walkRefuseOOMDeath
			if deathAftermath.IntN(2) == 0 {
				report.Observation.Cause.Kind = ""
			}
			if e == walkRefuseOOMDeath {
				// The accepted take may have run before the death on the lost connection.
				h.reconnectLater()
				report.Observation.At = h.clock.Now()
			}
			refused.failing = true
			if err := h.handle(report); err == nil {
				t.Fatal("the lifecycle check did not refuse the relaunch")
			}
			waitingDeath, deathCut = &report.Observation, e == walkRefuseOOMDeath
			checkDeath(*waitingDeath, deathCut, false)
			h.wantRefused(HoldProcessGone)
			accepted = false
		case walkRealDeath, walkCloseAfterDeath:
			generation := h.generation()
			if e == walkCloseAfterDeath {
				refused.failing = true
				if err := h.handle(death()); err == nil {
					t.Fatal("the lifecycle check did not refuse the relaunch")
				}
				checkDeath(death().Observation, false, false)
				if p := h.pending(); p.taken() {
					t.Fatalf("pending before the stream closes = %+v; want the take already returned", p)
				}
				refused.failing = false
				// The close's own probe finds the same dead process and retries its relaunch.
				h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				h.reconnectLater()
				h.wantState(StateLaunching)
			} else {
				h.must(death())
			}
			if finish != nil {
				finish(ErrCompactProcessGone, true)
			}
			for _, claim := range []Claim{h.claim(), h.store.load(h.token)} {
				wantEnd(claim.EndedWork, generation)
				if accepted {
					if p := claim.Pending; p == nil || p.Number != number || p.taken() || p.TurnStarted || p.Interrupted != taskRan {
						t.Errorf("task after death = %+v, want number %d back untaken, interrupted=%t", p, number, taskRan)
					}
				}
			}
			return
		case walkTurnStart:
			start(value)
			h.conn.SetStreaming(true)
			h.must(StreamTurnStart{Claim: h.token})
		case walkStreaming:
			h.reconnectLater()
			h.helloOf(running, true)
			h.answerAsk(true)
			if !running {
				start(value)
			}
		case walkTurnEnd:
			running = false
			endedTurns++
			if taskRan && reportSequence == 0 {
				reportSequence = endedTurns
			}
			h.conn.SetStreaming(false)
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
		case walkTakeTask:
			lastAsked = value
			answer := h.take()
			accepted = answer.Outcome == TakeOutcomeAccepted
			if accepted && sentAgain {
				wantSays(t, answer.Text, sentAgainTask)
				sentAgain = false
			}
			if accepted && running {
				t.Fatal("take accepted during a foreign turn")
			}
		case walkReport:
			h.reportOf(reportSequence, number)
			accepted, taskRan = false, false
			if p := h.claim().Pending; p != nil {
				t.Fatalf("completed task still pending: %+v", p)
			}
			check(e)
			if finish != nil && running {
				// The report finished the take, not the foreign turn or the compaction.
				number, reportSequence = 0, 0
				continuation = []takeWalkEvent{walkTurnEnd, walkRestart}
				break
			}
			if finish != nil {
				finish(nil, true)
				check(walkCompactEnd)
			}
			return
		}
		check(e)
	}
	if finish != nil {
		finish(nil, true)
		check(walkCompactEnd)
	}
	return
}
