package supervise

import (
	"testing"
)

func TestAStalePluginBelowTheUpdateContractMovesOnlyForWorkItOwes(t *testing.T) {
	t.Parallel()
	t.Run("between turns with a task owed, so it is relaunched at once", func(t *testing.T) {
		h := updateHarness(t, podUpdateContract-1)
		h.reach(StateReady)
		h.m.deps.PluginContract, h.m.deps.PluginRelaunchable = podUpdateContract, true
		recorded := h.locator()
		h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
		h.wantPrompts(0)

		h.must(StalePlugin{Claim: h.token, Trigger: "boot"})

		h.wantState(StateLaunching)
		c := h.wantRound("")
		if c.PluginRelaunchFor != podUpdateContract {
			t.Errorf("PluginRelaunchFor = %d, want this daemon's %d", c.PluginRelaunchFor, podUpdateContract)
		}
		resume := h.wantCalls("Resume", 1)[0]
		if resume.Previous == nil || *resume.Previous != recorded {
			t.Errorf("resumed over %+v, want the recorded process %+v: the relaunch keeps the pod and its disk", resume.Previous, recorded)
		}
		if resume.Spec.ResumeSessionFile != sessionFile {
			t.Errorf("resumed session file %q, want the claim's own %q", resume.Spec.ResumeSessionFile, sessionFile)
		}
		if p := h.pending(); p.Task != "implement the plan" || !p.ConfirmedAt.IsZero() {
			t.Errorf("pending after the relaunch = %+v, want the owed task kept for the new process", p)
		}
	})

	t.Run("in a turn whose end owes nothing, so it keeps its process", func(t *testing.T) {
		h := updateHarness(t, podUpdateContract-1)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
		h.must(StreamTurnStart{Claim: h.token})
		sent := h.wantPrompts(1)
		kept, spawned := h.locator(), len(h.calls("Spawn"))
		h.m.deps.PluginContract = podUpdateContract

		h.must(StalePlugin{Claim: h.token, Trigger: "boot"})

		if got := h.claim().State; got != StateWorking {
			t.Fatalf("the claim is %s while its worker runs a turn, want it left %s: ending that turn throws away whatever the worker had not pushed",
				got, StateWorking)
		}
		if p := h.pending(); p.Interrupted {
			t.Errorf("the task was taken back as interrupted while its turn still runs: %+v", p)
		}

		h.must(StreamTurnEnd{Claim: h.token})

		h.wantState(StateIdle)
		h.wantCalls("Resume", 0)
		h.wantCalls("Spawn", spawned)
		h.wantPrompts(len(sent))
		if c := h.claim(); c.PluginRelaunchFor != 0 || c.Locator == nil || *c.Locator != kept {
			t.Errorf("claim after the turn ended = %+v, want the process %+v kept and no relaunch recorded", c, kept)
		}
	})

	t.Run("in a turn with a task waiting behind it, so it is relaunched once that turn ends", func(t *testing.T) {
		h := updateHarness(t, podUpdateContract-1)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
		h.must(StreamTurnStart{Claim: h.token})
		h.m.deps.PluginContract = podUpdateContract
		h.must(StalePlugin{Claim: h.token, Trigger: "boot"})
		h.wantCalls("Resume", 0)
		h.oweNextTask()

		h.must(StreamTurnEnd{Claim: h.token})

		h.wantState(StateLaunching)
		h.wantCalls("Resume", 1)
		if c := h.claim(); c.PluginRelaunchFor != podUpdateContract {
			t.Errorf("PluginRelaunchFor after the turn ended = %d, want this daemon's %d", c.PluginRelaunchFor, podUpdateContract)
		}
	})

	t.Run("the reconnected shim replays the end of a turn a restart left open", func(t *testing.T) {
		h := updateHarness(t, podUpdateContract-1)
		h.reach(StateIdle)
		h.must(StreamTurnStart{Claim: h.token})
		h.wantState(StateWorking)
		h.restart()
		h.wantState(StateWorking)
		if !h.m.restoredTurn {
			t.Fatal("the restored claim does not hold the turn a restart left open; this test needs that open turn")
		}
		h.m.deps.PluginContract = podUpdateContract
		if c := h.claim(); c.PluginContract == 0 || c.PluginContract >= h.m.deps.PluginContract || !InstallsPlugin(c, nil) {
			t.Fatalf("the restored role registered plugin contract %d against this daemon's %d (installs plugin %t), want a Legion-plugin session below the daemon's contract",
				c.PluginContract, h.m.deps.PluginContract, InstallsPlugin(c, nil))
		}
		h.must(StalePlugin{Claim: h.token, Trigger: "boot"})
		if h.m.staleRelaunch == nil {
			t.Fatal("no relaunch is held for the turn")
		}
		h.oweNextTask()

		if err := h.handle(StreamHello{Claim: h.token, Generation: h.generation(), TurnEnds: true}); err != nil {
			t.Fatalf("the reconnected shim's hello = %v, want nil", err)
		}
		h.wantState(StateWorking)
		h.wantCalls("Resume", 0)

		h.mustQuiet(StreamTurnEnd{Claim: h.token, Generation: h.generation(), Number: 1})

		h.wantState(StateLaunching)
		resumed := h.wantCalls("Resume", 1)[0]
		if resumed.Spec.ResumeSessionFile != sessionFile {
			t.Errorf("the relaunch at the turn's end resumed session file %q, want the restored claim's own %q", resumed.Spec.ResumeSessionFile, sessionFile)
		}
		if c := h.claim(); c.PluginRelaunchFor != podUpdateContract {
			t.Errorf("PluginRelaunchFor after the turn ended = %d, want this daemon's %d", c.PluginRelaunchFor, podUpdateContract)
		}
	})
}

func TestAStalePluginBelowTheUpdateContractDropsTheHeldRelaunchWithItsProcess(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, podUpdateContract-2)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})
	h.m.deps.PluginContract = podUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	if h.m.staleRelaunch == nil {
		t.Fatal("no relaunch is held for the turn")
	}

	h.must(RequestStop{Claim: h.token, By: AskedByOperator})

	if h.m.staleRelaunch != nil {
		t.Errorf("the relaunch still waits for a turn of a process the claim no longer runs: %q", h.m.staleRelaunch.trigger)
	}
	h.wantCalls("Resume", 0)
}

func TestAStalePluginRelaunchThatDecidesNothingStillSendsTheWaitingTask(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, podUpdateContract-2)
	h.reach(StateIdle)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.m.deps.PluginContract = podUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	if h.m.staleRelaunch == nil {
		t.Fatal("no relaunch is held for the turn")
	}
	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request"})
	sent := len(h.prompts())
	h.must(RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: podUpdateContract,
	})

	h.must(StreamTurnEnd{Claim: h.token})

	h.wantState(StateIdle)
	h.wantCalls("Resume", 0)
	released := h.wantPrompts(sent + 1)[sent]
	if released.Message != "review the pull request" {
		t.Errorf("the task sent after the turn = %q, want the one that waited behind the relaunch", released.Message)
	}
}

func TestAStaleRegistrationNoInstallCanMoveIsAcceptedAtAnyContract(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name     string
		declared int
	}{
		{name: "below the update contract", declared: podUpdateContract - 1},
		{name: "at the update contract, under a later daemon", declared: podUpdateContract},
		{name: "above the update contract, under a later daemon still", declared: podUpdateContract + 1},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			h := updateHarness(t, testCase.declared)
			h.reach(StateReady)
			h.m.deps.PluginContract = podUpdateContract + 2
			h.m.deps.PluginRelaunchable = true
			h.m.deps.NoPluginInstall = func(Claim) bool { return true }
			h.m.claim.PluginRelaunchFor = h.m.deps.PluginContract

			h.must(RequestRegister{
				Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
				CapabilityHash: []byte("capability"), PluginContract: testCase.declared,
			})

			h.wantCalls("Resume", 0)
			c := h.claim()
			if c.Budgets != (Budgets{}) {
				t.Errorf("the registration left budgets %+v, want none charged", c.Budgets)
			}
			if c.PluginRelaunchFor != h.m.deps.PluginContract {
				t.Errorf("PluginRelaunchFor = %d, want the mark the earlier relaunch left, %d",
					c.PluginRelaunchFor, h.m.deps.PluginContract)
			}
			if c.PluginContract != testCase.declared {
				t.Errorf("PluginContract = %d, want the contract the process declared, %d", c.PluginContract, testCase.declared)
			}
		})
	}
}
