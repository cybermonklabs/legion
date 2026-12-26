package supervise

import "testing"

func freeCredits(gate *RefreshGate) int {
	var granted []*RefreshCredit
	for len(granted) <= wakeRate {
		c := gate.Admit()
		if c == nil {
			break
		}
		granted = append(granted, c)
	}
	for _, c := range granted {
		c.Release()
	}
	return len(granted)
}

func TestACreditWhoseTurnIsRunningIsCountedByACorrectionMadeDuringTheTurn(t *testing.T) {
	t.Parallel()
	gate := NewRefreshGate(wakeRate)
	h := pacedHarness(t, wakeRate, func(d *Deps) { d.RefreshGate = gate })
	h.reach(StateIdle)
	h.m.deps.PluginContract = refreshContract

	h.reportActivity()
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep", Credit: gate.Admit()})
	waiting := h.wantWaitingWake(WakePluginRefresh)

	type reading struct {
		wakeShown bool
		granted   [2]int
	}
	during := make(chan reading, 1)
	h.rt.HoldResume(func() {
		h.rt.HoldResume(nil)
		var r reading
		read := 0
		if w := h.m.View().WakeWaiting; w != nil && w.Kind == WakePluginRefresh {
			r.wakeShown = true
			read = 1
		}
		for sweep := range r.granted {
			gate.Correct(read)
			r.granted[sweep] = freeCredits(gate)
		}
		during <- r
	})

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantCalls("Resume", 1)
	var r reading
	select {
	case r = <-during:
	default:
		t.Fatal("the refresh's turn reached no relaunch, want it held inside the Resume it runs")
	}
	if r.wakeShown {
		t.Fatal("the claim's view still shows the refresh wake while its turn runs the relaunch, want the wake taken off the machine by the turn")
	}
	for sweep, granted := range r.granted {
		if granted != wakeRate-1 {
			t.Fatalf("correction %d made while the refresh's turn ran left the gate granting %d, want %d: the running turn's credit is still out",
				sweep+1, granted, wakeRate-1)
		}
	}
}

func TestACreditItsMachineNoLongerHoldsIsTakenBackAtTheSecondCorrection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		plant func(m *Machine)
	}{
		{"the machine let it go without giving it back", func(m *Machine) {
			m.disarm(TimerWake)
			m.wake = nil
			m.refreshCredit = nil
		}},
		{"the machine kept it with no refresh wake of its own", func(m *Machine) {
			m.disarm(TimerWake)
			m.wake = nil
		}},
		{"the machine holds it for the refresh wake it waits on", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gate := NewRefreshGate(wakeRate)
			h := pacedHarness(t, wakeRate, func(d *Deps) { d.RefreshGate = gate })
			h.reach(StateIdle)
			h.m.deps.PluginContract = refreshContract
			h.reportActivity()
			h.must(StalePlugin{Claim: h.token, Trigger: "sweep", Credit: gate.Admit()})
			h.wantWaitingWake(WakePluginRefresh)

			lost := tc.plant != nil
			read := 1
			if lost {
				h.m.mu.Lock()
				tc.plant(h.m)
				h.m.publish()
				h.m.mu.Unlock()
				if w := h.m.View().WakeWaiting; w != nil {
					t.Fatalf("the claim's view shows a %s wake after the planted path ended it, want none", w.Kind)
				}
				read = 0
			}

			gate.Correct(read)
			if got := freeCredits(gate); got != wakeRate-1 {
				t.Fatalf("the first correction after the credit was granted left the gate granting %d, want %d: a credit granted since the correction before is kept",
					got, wakeRate-1)
			}
			if got := len(h.records.of(creditTakenBackMessage)); got != 0 {
				t.Fatalf("the first correction wrote %d lines of a credit taken back, want none", got)
			}
			gate.Correct(read)
			want, lines := wakeRate-1, 0
			if lost {
				want, lines = wakeRate, 1
			}
			if got := freeCredits(gate); got != want {
				t.Fatalf("the second correction left the gate granting %d, want %d: a credit its machine no longer holds for a refresh wake is taken back, and one it holds is kept",
					got, want)
			}
			if got := len(h.records.of(creditTakenBackMessage)); got != lines {
				t.Fatalf("the second correction wrote %d lines of a credit taken back, want %d", got, lines)
			}
			h.m.mu.Lock()
			held := h.m.refreshCredit
			h.m.mu.Unlock()
			if lost && held != nil {
				t.Fatal("the machine still holds the credit the correction took back, want it holding none, so its next relaunch asks the gate")
			}
			if !lost && held == nil {
				t.Fatal("the machine lost the credit its waiting refresh wake holds, want it kept")
			}
		})
	}
}

func TestACreditedRefreshPostAClaimIgnoresGivesItsCreditBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(h *harness) Event
	}{
		{name: "stopped by an operator", end: func(h *harness) Event { return RequestStop{Claim: h.token, By: AskedByOperator} }},
		{name: "its session ended by the daemon", end: func(h *harness) Event { return RequestEnd{Claim: h.token, Reason: "its issue left the workflow"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gate := NewRefreshGate(wakeRate)
			h := pacedHarness(t, wakeRate, func(d *Deps) { d.RefreshGate = gate })
			h.reach(StateIdle)
			h.must(tc.end(h))
			h.wantState(StateQueued)
			h.m.deps.PluginContract = refreshContract

			for i := range wakeRate {
				credit := gate.Admit()
				if credit == nil {
					t.Fatalf("the gate refused the %dth credited post to a claim %s, want every credit of the ignored posts back", i+1, tc.name)
				}
				if err := h.handle(StalePlugin{Claim: h.token, Trigger: "sweep", Credit: credit}); err != nil {
					t.Fatalf("the credited post to a claim %s: %v", tc.name, err)
				}
			}

			h.wantState(StateQueued)
			if got := admissions(t, gate, wakeRate+1); got != wakeRate {
				t.Fatalf("the gate granted %d after %d credited posts a claim %s ignored, want %d: an ignored post's credit comes back",
					got, wakeRate, tc.name, wakeRate)
			}
		})
	}
}
