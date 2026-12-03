package supervise

import "testing"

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
		for _, state := range []ClaimState{StateReady, StateWorking} {
			t.Run(string(state), func(t *testing.T) {
				h := newBareTakeHarness(t)
				withWaits(&h.deps)
				h.manualTakes()
				c := fixture(state)
				c.PluginContract = testTakeContract
				h.restore(c)

				if got := h.m.turns; got != (turnCount{}) {
					t.Errorf("take turn count after push restore = %+v; want no take count", got)
				}
				if got := h.m.connSeen; got != viewWhole {
					t.Errorf("view after push restore = %v; want %v", got, viewWhole)
				}

				// Ready receives a blind end, while Working receives the normal turn end.
				h.must(StreamTurnEnd{Claim: h.token})
				if got := h.m.turns; got != (turnCount{}) {
					t.Errorf("take turn count after push end = %+v; want no take count", got)
				}
			})
		}
	})

	t.Run("close with an unnumbered pending row", func(t *testing.T) {
		h := newBareTakeHarness(t)
		withWaits(&h.deps)
		h.manualTakes()
		c := fixture(StateWorking)
		c.PluginContract = testTakeContract
		h.restore(c)
		h.helloOf(true, true)
		h.wantState(StateWorking)
		h.must(StreamClosed{Claim: h.token})
		h.wantUnarmed("after the close with a push row", TimerRegistration)

		if got := h.m.connSeen; got != viewWhole {
			t.Fatalf("view after the close with a push row = %v; want no take view change", got)
		}
	})
}
