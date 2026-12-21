package supervise

import (
	"testing"
	"time"
)

func TestR1RegistrationWait(t *testing.T) {
	for _, tc := range []struct {
		name       string
		registered bool
		repeated   bool
	}{
		{name: "never_registers"},
		{name: "never_ready", registered: true},
		{name: "reregister_preserves_first_hello", registered: true, repeated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			h.rt.ProvisionGrace = 20 * time.Minute
			h.start(queuedClaim())
			h.launch()
			h.advance(4 * time.Minute)
			h.connect()
			origin := h.clock.Now()
			alive := h.locator()
			generation := h.generation()
			wantState := StateShimConnected
			if tc.registered {
				h.advance(5 * time.Minute)
				h.register()
				wantState = StateRegistered
			}

			h.advance(origin.Add(6 * time.Minute).Sub(h.clock.Now()))

			h.wantCalls("Suspend", 0)
			h.wantBudgets(Budgets{})
			h.wantState(wantState)
			if h.locator() != alive || h.generation() != generation {
				t.Fatal("the post-hello start was replaced at the former six-minute bound")
			}
			if tc.registered {
				h.advance(origin.Add(11 * time.Minute).Sub(h.clock.Now()))
				h.wantCalls("Suspend", 0)
				h.wantBudgets(Budgets{})
				h.wantState(StateRegistered)
			}
			if tc.repeated {
				h.advance(origin.Add(40 * time.Minute).Sub(h.clock.Now()))
				h.register()
				h.wantState(StateRegistered)
			}
			h.advance(origin.Add(66*time.Minute - time.Nanosecond).Sub(h.clock.Now()))
			h.wantCalls("Suspend", 0)
			h.wantBudgets(Budgets{})
			h.wantState(wantState)

			h.advance(time.Nanosecond)

			if stopped := h.wantCalls("Suspend", 1)[0]; stopped.Locator != alive {
				t.Errorf("stopped %+v, want the original unready process %+v", stopped.Locator, alive)
			}
			h.wantCalls("Release", 0)
			h.wantBudgets(Budgets{LaunchFailures: 1})
			h.wantState(StateLaunching)
			if h.generation() != generation+1 {
				t.Errorf("generation = %d, want %d", h.generation(), generation+1)
			}
			if tc.registered {
				resumed := h.wantCalls("Resume", 1)[0]
				if resumed.Spec.ResumeSessionFile != sessionFile {
					t.Errorf("resumed %q, want the registered session file %q", resumed.Spec.ResumeSessionFile, sessionFile)
				}
			} else {
				h.wantCalls("Spawn", 2)
			}
		})
	}
}
