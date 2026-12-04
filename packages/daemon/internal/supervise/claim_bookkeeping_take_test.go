package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestClearLostCompactionKeepsPushBookkeepingAtZero(t *testing.T) {
	h := newBareTakeHarness(t)
	h.deps.TaskTakeContract = 0
	c := fixture(StateReady)
	c.PluginContract = testTakeContract
	h.restore(c)
	lost := &compacting{back: StateReady}
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	h.m.lostCompaction = lost
	h.m.clearLostCompaction()
	if h.m.lostCompaction != lost {
		t.Fatal("the push claim lost its dropped compaction at switch zero")
	}
}

func TestTurnEndedDuringCompactionDoesNotWriteAtSwitchZero(t *testing.T) {
	h := newBareTakeHarness(t)
	h.deps.TaskTakeContract = 0
	c := fixture(StateWorking)
	c.PluginContract = testTakeContract
	h.restore(c)

	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	counted := &countingStore{Store: h.store}
	h.m.deps.Store = counted
	h.m.compacting = &compacting{inTurn: true, back: StateReady}
	if err := turnEnded(h.m, h.ctx, nil); err != nil {
		t.Fatalf("turn end under compaction: %v", err)
	}
	if writes := counted.writes(); len(writes) != 0 {
		t.Errorf("turn end asked the store for %v, want no writes at switch zero", writes)
	}
	if run := h.m.compacting; run.inTurn || run.back != StateIdle {
		t.Errorf("compaction inTurn = %t, back = %s; want false and idle", run.inTurn, run.back)
	}
}

func TestRunningVerdictLeavesEarlierPushTakeBackAtSwitchZero(t *testing.T) {
	h := newBareTakeHarness(t)
	h.deps.TaskTakeContract = 0
	c := fixture(StateReady)
	c.PluginContract, c.Generation = testTakeContract, 2
	c.Pending = &Delivery{ID: "push-id", Number: 0}
	c.EndedWork = EndedWork{Cause: "earlier end", Generation: 1, TookBack: c.Pending.ID}
	h.restore(c)

	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	counted := &countingStore{Store: h.store}
	h.m.deps.Store = counted
	cleared, delivery := h.m.reportedProcess(runtime.Observation{Kind: runtime.Alive})
	if cleared || delivery || h.m.deathTookBackPending() {
		t.Errorf("running verdict: cleared=%t, delivery=%t, take-back pending=%t; want all false",
			cleared, delivery, h.m.deathTookBackPending())
	}
	if e := h.m.claim.EndedWork; e.SentAgain != "" || e.TookBack != c.Pending.ID {
		t.Errorf("running verdict left SentAgain=%q, TookBack=%q; want empty and %q", e.SentAgain, e.TookBack, c.Pending.ID)
	}
	if writes := counted.writes(); len(writes) != 0 {
		t.Errorf("running verdict asked the store for %v, want no writes at switch zero", writes)
	}
}

func TestTakeBookkeepingFollowsTheClaimContract(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		contract int
		take     bool
	}{
		{"push claim below the switch", testTakeContract - 1, false},
		{"take claim at the switch", testTakeContract, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareTakeHarness(t)
			withWaits(&h.deps)
			h.deps.PluginContract = tc.contract
			h.manualTakes()
			c := fixture(StateReady)
			c.PluginContract, c.Pending = tc.contract, nil
			// A previous launch could have had a task even when this plugin uses push.
			c.TaskWritten = 1
			h.restore(c)

			wantRestoredView, wantClosedView := viewWhole, viewWhole
			var wantGeneration, wantTurns uint64
			if tc.take {
				wantRestoredView, wantClosedView = viewNoHello, viewClosed
				wantGeneration, wantTurns = c.Generation, 2
			}
			if got := h.m.connSeen; got != wantRestoredView {
				t.Errorf("view after restore = %v; want %v", got, wantRestoredView)
			}
			if got := h.m.turns.generation; got != wantGeneration {
				t.Errorf("take count generation after restore = %d; want %d", got, wantGeneration)
			}
			if armed := h.armed(TimerRegistration); armed != tc.take {
				t.Errorf("reconnect deadline after restore = %t; want %t", armed, tc.take)
			}

			h.conns.Register(h.token, h.conn)
			h.must(StreamHello{Claim: h.token, Generation: c.Generation, BacklogWhole: false})
			if h.m.connSeen != viewWhole || h.m.turns.cut != tc.take {
				t.Errorf("hello left view %v and backlog cut %t; want a whole view and backlog cut %t", h.m.connSeen, h.m.turns.cut, tc.take)
			}
			h.wantUnarmed("after the hello with no task", TimerRegistration, TimerTake, TimerTurnStart, TimerReport)

			h.must(StreamClosed{Claim: h.token})
			if got := h.m.connSeen; got != wantClosedView {
				t.Errorf("view after close = %v; want %v", got, wantClosedView)
			}
			h.wantUnarmed("after the close with no task", TimerRegistration, TimerTake, TimerTurnStart, TimerReport)
			h.connect()

			h.must(StreamTurnEnd{Claim: h.token}) // No start frame: the blind end handler.
			h.must(StreamTurnStart{Claim: h.token})
			h.must(StreamTurnEnd{Claim: h.token})
			if got := h.m.turns.ended; got != wantTurns {
				t.Errorf("take turns counted = %d; want %d", got, wantTurns)
			}
			h.wantState(StateIdle)

			h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
			if p := h.pending(); (p.Number != 0) != tc.take {
				t.Errorf("pending task number = %d; want numbered = %t", p.Number, tc.take)
			}
			if armed := h.armed(TimerTake); armed != tc.take {
				t.Errorf("take timer for the next task = %t; want %t", armed, tc.take)
			}
		})
	}

	t.Run("take claim restored with an unnumbered pending row", func(t *testing.T) {
		for _, state := range []ClaimState{StateRegistered, StateReady, StateWorking} {
			t.Run(string(state), func(t *testing.T) {
				h := newBareTakeHarness(t)
				withWaits(&h.deps)
				h.manualTakes()
				c := fixture(state)
				c.PluginContract = testTakeContract
				h.restore(c)

				want := turnCount{generation: c.Generation}
				if got := h.m.turns; got != want {
					t.Errorf("take turn count after push restore = %+v; want %+v", got, want)
				}
				if got := h.m.connSeen; got != viewNoHello {
					t.Errorf("view after push restore = %v; want %v", got, viewNoHello)
				}

				// Ready receives a blind end, Working a normal end, and Registered loses the count.
				if state == StateRegistered {
					h.m.turns.known = true
				} else {
					want.ended = 1
				}
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				if got := h.m.turns; got != want {
					t.Errorf("take turn count after push end = %+v; want %+v", got, want)
				}
			})
		}
	})

	t.Run("push row retires before the next take", func(t *testing.T) {
		h := newBareTakeHarness(t)
		h.manualTakes()
		c := fixture(StateWorking)
		c.PluginContract = testTakeContract
		h.restore(c)
		h.helloOf(true, true)
		h.wantState(StateWorking)
		if got := h.m.connSeen; got != viewWhole {
			t.Errorf("hello with a push row left view %v; want whole", got)
		}
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.wantState(StateIdle)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the push row's turn left %+v pending; want it retired", p)
		}

		number := h.takeOf("the next task")
		if count := h.m.turns; count.known || count.ended != 1 {
			t.Errorf("turn count at take = %+v; want one observed end and an unknown total", count)
		}
		h.must(StreamTurnStart{Claim: h.token})
		h.reportOf(1, 0) // The producer reports the earlier push turn while the take's turn runs.
		if p := h.pending(); p.Number != number || !p.startRecorded() {
			t.Fatalf("pending after the late push report = %+v; want task %d still in its turn", p, number)
		}
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.reportOf(2, number)
		h.wantFinishedTask(number)
	})

	t.Run("close with an unnumbered pending row", func(t *testing.T) {
		h := newBareTakeHarness(t)
		withWaits(&h.deps)
		h.manualTakes()
		c := fixture(StateWorking)
		c.PluginContract = testTakeContract
		c.Pending.Phase, c.Pending.Generation = phase.Implementing, 7
		h.restore(c)
		h.helloOf(true, true)
		h.wantState(StateWorking)
		h.reconnectLater()
		h.wantUnarmed("after the close with a push row", TimerRegistration)
		if got := h.m.connSeen; got != viewClosed {
			t.Errorf("view after the close with a push row = %v; want closed", got)
		}
		if cuts, wholes := len(h.records.of(viewCutLine)), len(h.records.of(viewWholeLine)); cuts != 0 || wholes != 0 {
			t.Errorf("the push row logged %d view cuts and %d whole views; want none", cuts, wholes)
		}
		if retired, err := h.m.RetireStoppedTask(h.ctx, c.Pending.Phase, c.Pending.Generation, 0); !retired || err != nil {
			t.Fatalf("drop the push row = %t, %v; want retired", retired, err)
		}
		h.wantUnarmed("after the push row is dropped", TimerRegistration)
		h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
		if p := h.pending(); p.Number == 0 {
			t.Fatalf("pending = %+v; want a numbered task", p)
		}
		h.wantArmedFromNow(TimerRegistration, h.m.reconnectBound(), "after queueing a take behind the closed view")
		h.wantUnarmed("while the view is closed", TimerTurnStart, TimerReport)
	})
}

func takeClaimHoldingPushRow(t *testing.T) *takeHarness {
	t.Helper()
	h := newBareTakeHarness(t)
	h.restore(fixture(StateQueued))
	h.reach(StateReady)
	c := h.claim()
	if c.PluginContract != testTakeContract || c.TaskWritten != 0 || c.Pending == nil || c.Pending.Number != 0 {
		t.Fatalf("plugin contract = %d, task written = %d, pending = %+v; want a take claim holding a push row and no numbered task written",
			c.PluginContract, c.TaskWritten, c.Pending)
	}
	if !h.m.counted().known {
		t.Fatal("the new process should start with a known turn count")
	}
	return h
}

func TestACutBacklogLosesTheTakeTurnCountOverAPushRow(t *testing.T) {
	h := takeClaimHoldingPushRow(t)
	h.reconnectLater()
	if !h.m.turns.known {
		t.Fatal("the close alone lost the turn count")
	}

	h.helloOf(false, false)

	if count := h.m.turns; count.known || !count.cut {
		t.Fatalf("turn count after the cut hello = %+v; want an unknown count and a cut backlog", count)
	}
}

func TestAStartOverAnOpenTurnLosesTheTakeTurnCountOverAPushRow(t *testing.T) {
	h := takeClaimHoldingPushRow(t)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	if _, open := h.claim().OpenTurn(); !open || !h.m.turns.known {
		t.Fatal("the first start should leave an open turn and a known turn count")
	}

	h.must(StreamTurnStart{Claim: h.token})

	if h.m.turns.known {
		t.Fatal("the second start left the turn count known")
	}
}
