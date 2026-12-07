package supervise

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestTakeHelloWithoutARowStartsTheNextValuesWait(t *testing.T) {
	h := newBareTakeHarness(t)
	h.manualTakes()
	withWaits(&h.deps)
	c := reconnectFixture(StateReady)
	c.Pending.Phase, c.Pending.Generation = phase.Implementing, 1
	h.restore(c)
	retireFixturePhaseTask(h)
	h.helloOf(true, false)

	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
	wantUnseenTakeRewrite(t, h)
}

func wantUnseenTakeRewrite(t *testing.T, h *takeHarness) {
	t.Helper()
	number := h.pending().Number
	writes := len(h.taskValues().written())
	h.advance(takeBound)
	h.observe(runtime.Alive)
	if got := h.taskValues().written(); len(got) != writes+1 || got[writes].Number != number {
		t.Fatalf("after the first bound the writes are %+v, want a rewrite of task %d", got, number)
	}
	if listed := h.m.UnseenTaskValue(); listed == nil || listed.Task != number {
		t.Fatalf("unseen value = %+v, want task %d", listed, number)
	}
	h.wantCharges()
}

func TestTakeSweepEndsARestoredTurnOnAWholeConnection(t *testing.T) {
	t.Run("refused end write", func(t *testing.T) {
		h := waitsHarness(t)
		h.manualTakes()
		h.reach(StateWorking)
		number := h.pending().Number
		h.store.fail("PutClaim", checkRefusal())
		if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); SortClaimWriteFailure(err) != WriteRefused {
			t.Fatalf("turn end answered %v, want the refused write", err)
		}
		h.store.fail("PutClaim", nil)
		h.wantState(StateWorking)
		h.advance(testProbe)

		h.conn.SetStreaming(false)
		h.observe(runtime.Alive)
		h.wantState(StateIdle)
		if p := h.pending(); p.Number != number || !p.startRecorded() || h.m.reportWaitNow() != waitReport {
			t.Fatalf("after the sweep: pending %+v, want task %d waiting for its report", p, number)
		}
	})
	t.Run("numbered task queued after hello", func(t *testing.T) {
		h := newBareTakeHarness(t)
		h.manualTakes()
		c := reconnectFixture(StateWorking)
		c.Pending, c.TaskTaken, c.TaskWritten = nil, 0, 0
		h.restore(c)
		// The first ask gets no answer. The connection is whole, but the restore question stands.
		h.conn.FailGetState(errBoom)
		h.helloOf(true, false)
		h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
		h.wantState(StateWorking)
		h.conn.FailGetState(nil)
		h.observe(runtime.Alive)
		h.wantState(StateIdle)
		h.mustTake()
	})
}

func TestTakeHelloWithoutARowDropsTheStalePluginsAsk(t *testing.T) {
	h := newBareTakeHarness(t)
	h.manualTakes()
	h.deps.PluginContract, h.deps.PluginRelaunchable = testTakeContract+1, true
	c := reconnectFixture(StateReady)
	c.Pending.ConfirmedAt, c.Pending.TakenText, c.TaskTaken = epoch, c.Pending.Task, 1
	h.restore(c)
	if !h.m.askTurn {
		t.Fatal("restore did not set up the stale-plugin ask")
	}
	h.mustReport(nil)
	h.wantFinishedTask(1)
	h.helloOf(true, false)
	h.m.mu.Lock()
	ask, at, trigger := h.m.askTurn, h.m.askedAt, h.m.askTrigger
	h.m.mu.Unlock()
	if ask || !at.IsZero() || trigger != "" {
		t.Errorf("stale-plugin ask survived the no-task hello: waiting=%t at=%v trigger=%q", ask, at, trigger)
	}
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	h.wantState(StateLaunching)
}

func TestTakeRetirementClearsTheRestoredHandoffBeforeHello(t *testing.T) {
	h := newBareTakeHarness(t)
	h.manualTakes()
	c := reconnectFixture(StateWorking)
	c.Pending.TurnStarted = false
	h.restore(c)
	h.mustReport(nil)
	h.wantFinishedTask(1)

	h.m.mu.Lock()
	restored := h.m.restoredHandoff
	h.m.mu.Unlock()
	if restored {
		t.Error("the restored handoff survived retirement of its take")
	}
	h.helloOf(false, false)
	h.wantState(StateIdle)
	number := h.takeOf("the next task")
	h.must(StreamTurnStart{Claim: h.token})
	h.reportHeldOf(2, 0, number)
	if p := h.pending(); p.Number != number || !p.awaitsStart() {
		t.Fatalf("after the foreign report: pending %+v, want task %d put back awaiting its turn", p, number)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.observe(runtime.Gone)
	if p := h.pending(); p.Number != number || p.Interrupted {
		t.Fatalf("after death: pending %+v, want task %d unstarted and not cut", p, number)
	}
}

func TestTakeRestoreKeepsAnEarlierProcessesCut(t *testing.T) {
	h := newBareTakeHarness(t)
	h.manualTakes()
	c := reconnectFixture(StateIdle)
	c.Pending.Interrupted = true
	c.EndedWork = EndedWork{At: epoch, Cause: endStopped, Generation: c.Generation - 1, TaskTurn: true}
	h.restore(c)
	h.helloOf(true, false)
	h.answerAsk(false)
	h.observe(runtime.Gone)
	const line = "supervise: the relaunch ended work the agent had running"
	records := h.records.of(line)
	if len(records) != 1 {
		t.Fatalf("end records logged = %d, want one for this process", len(records))
	}
	wantAttr(t, records[0], "taskTurn", "false")
	if end := h.claim().EndedWork; !end.TaskTurn || end.Earlier == nil || !end.Earlier.TaskTurn || end.Earlier.Generation != c.Generation-1 {
		t.Fatalf("ended work = %+v (earlier: %+v), want the earlier cut preserved", end, end.Earlier)
	}
}

func TestCompactionEndAnswersSuspendedForAHeldStop(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		suspend, reportDue, inTurn bool
		writeOwed                  bool
	}{
		{name: "stop alone"},
		{name: "stop before suspension", suspend: true},
		{name: "stop waiting for report", reportDue: true},
		{name: "stop and suspension waiting for report", suspend: true, reportDue: true},
		{name: "stop and suspension waiting with an owed write", suspend: true, reportDue: true, writeOwed: true},
		{name: "stop waiting through a turn", reportDue: true, inTurn: true},
		{name: "stop and suspension waiting through a turn", suspend: true, reportDue: true, inTurn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, number := overATakesEndedTurn(t, queuedClaim())
			kept := h.locator()
			release, compacted := h.compactHeld()
			t.Cleanup(release)
			if err := h.handle(operatorStopOf(h.token)); !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("stop answered %v, want it held for the report", err)
			}
			if tc.suspend {
				holdsTakeSuspension(h)
			}
			if !tc.reportDue {
				h.mustReport(nil)
				h.wantFinishedTask(number)
			}
			if tc.inTurn {
				h.must(StreamTurnStart{Claim: h.token})
			}
			h.wantState(StateWorking)
			waitLines := len(h.logs.lines(reportWaitsLine, "held=suspension"))
			suspensionLines := len(h.logs.lines("held=suspension"))
			wantErr, wantStored := ErrCompactSuspended, StateIdle
			if tc.writeOwed {
				wantErr, wantStored = brokenConnection(), StateWorking
				h.store.fail("PutClaim", wantErr)
				defer h.store.fail("PutClaim", nil)
			}
			release()
			err := <-compacted
			switch {
			case tc.inTurn:
				h.wantState(StateWorking)
				h.wantCalls("Release", 0)
				if tc.suspend {
					waitLines = len(h.logs.lines(reportWaitsLine, "held=suspension"))
					h.mustQuiet(StreamTurnEnd{Claim: h.token})
					h.wantStopStillHeld(number, kept, "after the turn")
					if got := len(h.logs.lines(reportWaitsLine, "held=suspension")); got != waitLines+1 {
						t.Errorf("turn end logged %d suspension waiting lines, want one", got-waitLines)
					}
				}
			case tc.reportDue:
				h.wantStopStillHeld(number, kept, "after the compaction")
				if got := h.store.load(h.token).State; got != wantStored {
					t.Errorf("stored claim after compaction = %s, want %s", got, wantStored)
				}
				if tc.suspend {
					if got := len(h.logs.lines(reportWaitsLine, "held=suspension")); got != waitLines+1 {
						t.Errorf("compaction end logged %d suspension waiting lines, want one", got-waitLines)
					}
				}
			default:
				h.wantStoppedFrom(kept)
				if tc.suspend {
					if got := len(h.logs.lines("held=suspension")); got != suspensionLines {
						t.Errorf("compaction end logged %d suspension waiting lines, want none", got-suspensionLines)
					}
				}
			}
			h.wantCalls("Suspend", 0)
			if !errors.Is(err, wantErr) {
				t.Fatalf("compaction answered %v with a held stop, want %v", err, wantErr)
			}
		})
	}
}

func TestHeldStopRunsAtTurnEndBeforeSuspension(t *testing.T) {
	for _, tc := range []struct {
		name                string
		successor, answered bool
	}{
		{name: "no pending task"},
		{name: "numbered successor", successor: true},
		{name: "ordered answer", successor: true, answered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, number := overATakesEndedTurn(t, queuedClaim())
			kept := h.locator()
			h.wantStopHeld(h.handle(operatorStopOf(h.token)), number, kept, "the report wait's bound")
			holdsTakeSuspension(h)
			h.must(StreamTurnStart{Claim: h.token})
			h.mustReport(nil)
			h.wantFinishedTask(number)
			if tc.successor {
				h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
			}

			ev := Event(StreamTurnEnd{Claim: h.token})
			if tc.answered {
				h.reconnectLater()
				h.helloOf(false, false)
				ev = StreamTurnAnswered{Claim: h.token, Ask: h.conn.LastAsk()}
			}
			err := h.handleQuiet(ev)
			h.wantStoppedFrom(kept)
			h.wantCalls("Suspend", 0)
			if err != nil {
				t.Fatalf("turn end answered %v after the held stop ran, want no error", err)
			}
		})
	}
}

func TestTakeTurnStartAfterRestartDuringCompaction(t *testing.T) {
	for _, take := range []bool{false, true} {
		name := "untaken task"
		if take {
			name = "report still due"
		}
		t.Run(name, func(t *testing.T) {
			h := waitsHarness(t)
			h.manualTakes()
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
			if take {
				h.mustTake()
				h.must(StreamTurnStart{Claim: h.token})
				h.advance(time.Second)
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
			}
			release, compacted := h.compactHeld()
			t.Cleanup(func() { release(); <-compacted })
			h.restart()
			wantStartAfterCompactionRestart(t, h)
		})
	}
}

func TestTakeTurnStartAfterRestartWithATurnEndedDuringCompaction(t *testing.T) {
	for _, tc := range []struct {
		name           string
		reportFinishes bool
	}{
		{name: "untaken task"},
		{name: "report finishes during a foreign turn", reportFinishes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := waitsHarness(t)
			h.manualTakes()
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
			if tc.reportFinishes {
				h.mustTake()
				h.must(StreamTurnStart{Claim: h.token})
				h.advance(time.Second)
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
			}
			release, compacted := h.compactHeld()
			t.Cleanup(func() { release(); <-compacted })
			h.advance(time.Second)
			h.must(StreamTurnStart{Claim: h.token})
			if tc.reportFinishes {
				number := h.pending().Number
				h.mustReport(nil)
				h.wantFinishedTask(number)
			}
			h.advance(time.Second)
			h.mustQuiet(StreamTurnEnd{Claim: h.token})

			h.restart()
			wantStartAfterCompactionRestart(t, h)
		})
	}
}

func wantStartAfterCompactionRestart(t *testing.T, h *takeHarness) {
	t.Helper()
	h.wantState(StateWorking)
	h.helloOf(true, true)
	h.advance(time.Second)
	started, starts := h.clock.Now(), len(h.records.of(turnStartedLine))

	h.must(StreamTurnStart{Claim: h.token})
	if c := h.store.load(h.token); !c.LastTurnStart.Equal(started) {
		t.Errorf("stored turn start = %s, want %s", c.LastTurnStart, started)
	}
	if step := h.store.step(h.token); !step.TurnStartedAt.Equal(started) {
		t.Errorf("stored step's turn start = %s, want %s", step.TurnStartedAt, started)
	}
	if got := len(h.records.of(turnStartedLine)); got != starts+1 {
		t.Errorf("turn start lines = %d, want %d", got, starts+1)
	}
}

func TestTakeTurnEndClearsTheStreamingAnswerAfterHTTPFinish(t *testing.T) {
	h, number := overATakesEndedTurn(t, queuedClaim())
	release, compacted := h.compactHeld()
	t.Cleanup(release)
	h.reconnectLater()
	h.helloOf(false, true)
	h.answerAsk(true)
	h.mustReport(nil)
	h.wantFinishedTask(number)
	wantTurnEndClearsAnswerAdmission(t, h)
	release()
	if err := <-compacted; err != nil {
		t.Fatal(err)
	}
	wantNextTakeStartsDuringCompaction(t, h)
}

func wantTurnEndClearsAnswerAdmission(t *testing.T, h *takeHarness) {
	t.Helper()
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.m.mu.Lock()
	admitted := h.m.admittedByAnswer
	h.m.mu.Unlock()
	if admitted {
		t.Fatal("the streaming answer survived its turn end while compaction was still running")
	}
}

func wantNextTakeStartsDuringCompaction(t *testing.T, h *takeHarness) {
	t.Helper()
	number := h.takeOf("the next task")
	releaseNext, compactedNext := h.compactHeld()
	t.Cleanup(releaseNext)
	h.must(StreamTurnStart{Claim: h.token})
	releaseNext()
	if err := <-compactedNext; err != nil {
		t.Fatal(err)
	}
	h.wantState(StateWorking)
	if p := h.pending(); p.Number != number || !p.startRecorded() {
		t.Fatalf("pending %+v, want the turn started for task %d", p, number)
	}
}

func TestTakeSuspensionDeadlineStopsBeforeTheOwedFinishDuringCompaction(t *testing.T) {
	h, number := overATakesEndedTurn(t, queuedClaim())
	h.store.fail("RetireDelivery", errBoom)
	if err := h.reportTurn(number, nil); !errors.Is(err, errBoom) {
		t.Fatalf("report answered %v, want the finish's refused write", err)
	}
	wantDeadlineSuspendsWithOwedFinish(t, h, number)
}

func wantDeadlineSuspendsWithOwedFinish(t *testing.T, h *takeHarness, number uint64) {
	t.Helper()
	release, compacted := h.compactHeld()
	t.Cleanup(release)
	holdsTakeSuspension(h)

	h.advance(testStop)
	h.wantState(StateSuspended)
	h.wantCalls("Suspend", 1)
	if p := h.pending(); p.Number != number || !p.startRecorded() {
		t.Fatalf("pending %+v, want the finished take of task %d still owed", p, number)
	}
	h.store.fail("RetireDelivery", nil)
	release()
	if err := <-compacted; !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("compaction answered %v, want the process gone", err)
	}
	h.advance(testRPC)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending %+v after the store recovered, want task %d finished", p, number)
	}
}
