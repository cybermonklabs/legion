package supervise

import (
	"testing"
)

func TestAStalePluginBelowTheUpdateContractIsRelaunchedWhenItsTurnEnds(t *testing.T) {
	t.Parallel()
	t.Run("idle, so it is relaunched at once", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract-1)
		h.reach(StateReady)
		h.m.deps.PluginContract = PodUpdateContract
		recorded := h.locator()

		h.reportActivity()
		h.must(StalePlugin{Claim: h.token, Trigger: "boot"})

		h.wantState(StateLaunching)
		h.wantPrompts(0)
		c := h.wantRound("")
		if c.PluginRelaunchFor != PodUpdateContract {
			t.Errorf("PluginRelaunchFor = %d, want this daemon's %d", c.PluginRelaunchFor, PodUpdateContract)
		}
		resume := h.wantCalls("Resume", 1)[0]
		if resume.Previous == nil || *resume.Previous != recorded {
			t.Errorf("resumed over %+v, want the recorded process %+v: the relaunch keeps the pod and its disk", resume.Previous, recorded)
		}
		if resume.Spec.ResumeSessionFile != sessionFile {
			t.Errorf("resumed session file %q, want the claim's own %q", resume.Spec.ResumeSessionFile, sessionFile)
		}
	})

	t.Run("in a turn, so it is relaunched once that turn ends", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract-1)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
		h.must(StreamTurnStart{Claim: h.token})
		h.m.deps.PluginContract = PodUpdateContract

		h.must(StalePlugin{Claim: h.token, Trigger: "boot"})

		if got := h.claim().State; got != StateWorking {
			t.Fatalf("the claim is %s while its worker runs a turn, want it left %s: ending that turn throws away whatever the worker had not pushed, and a worker below this contract cannot be asked to push first",
				got, StateWorking)
		}
		h.wantCalls("Resume", 0)
		if p := h.pending(); p.Interrupted {
			t.Errorf("the task was taken back as interrupted while its turn still runs: %+v", p)
		}

		h.reportActivity()
		h.must(StreamTurnEnd{Claim: h.token})

		h.wantState(StateLaunching)
		h.wantCalls("Resume", 1)
		if c := h.claim(); c.PluginRelaunchFor != PodUpdateContract {
			t.Errorf("PluginRelaunchFor after the turn ended = %d, want this daemon's %d", c.PluginRelaunchFor, PodUpdateContract)
		}
	})

	t.Run("in a turn of its own a restart left open, so it is relaunched once the reconnected shim says that turn is over", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract-1)
		h.reach(StateIdle)
		h.must(StreamTurnStart{Claim: h.token})
		h.wantState(StateWorking)
		h.restart()
		if !h.m.askFirst {
			t.Fatal("the restored claim has nothing to ask its agent; this test needs the question a restart leaves open")
		}
		h.m.deps.PluginContract = PodUpdateContract
		h.must(StalePlugin{Claim: h.token, Trigger: "boot"})
		if h.m.staleRelaunch == nil {
			t.Fatal("no relaunch is held for the turn")
		}
		h.conn.SetStreaming(false)
		h.reportActivity()

		if err := h.handle(StreamHello{Claim: h.token, Generation: h.generation()}); err != nil {
			t.Fatalf("the reconnected shim's hello = %v, want nil: the turn's end runs the relaunch held for it", err)
		}

		h.wantState(StateLaunching)
		h.wantCalls("Resume", 1)
		if c := h.claim(); c.PluginRelaunchFor != PodUpdateContract {
			t.Errorf("PluginRelaunchFor after the turn ended = %d, want this daemon's %d", c.PluginRelaunchFor, PodUpdateContract)
		}
	})
}

func TestAStalePluginBelowTheUpdateContractRetiresTheFinishedTaskBeforeItRelaunches(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract-2)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})
	sent := h.wantPrompts(1)
	h.m.deps.PluginContract = PodUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	h.reportActivity()
	h.must(StreamTurnEnd{Claim: h.token})

	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	h.wantPrompts(len(sent))
	if p := h.claim().Pending; p != nil {
		t.Errorf("pending after the relaunch = %+v, want the finished turn's task retired, not taken back for the new process", p)
	}
}

func TestAStalePluginBelowTheUpdateContractDropsTheHeldRelaunchWithItsProcess(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract-2)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})
	h.m.deps.PluginContract = PodUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	if h.m.staleRelaunch == nil {
		t.Fatal("no relaunch is held for the turn")
	}

	h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})

	if h.m.staleRelaunch != nil {
		t.Errorf("the relaunch still waits for a turn of a process the claim no longer runs: %q", *h.m.staleRelaunch)
	}
	h.wantCalls("Resume", 0)
}

func TestAStalePluginRelaunchThatDecidesNothingStillSendsTheWaitingTask(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract-2)
	h.reach(StateIdle)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.m.deps.PluginContract = PodUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	if h.m.staleRelaunch == nil {
		t.Fatal("no relaunch is held for the turn")
	}
	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request"})
	sent := len(h.prompts())
	h.must(RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: PodUpdateContract,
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
		{name: "below the update contract", declared: PodUpdateContract - 1},
		{name: "at the update contract, under a later daemon", declared: PodUpdateContract},
		{name: "above the update contract, under a later daemon still", declared: PodUpdateContract + 1},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			h := updateHarness(t, testCase.declared)
			h.reach(StateReady)
			h.m.deps.PluginContract = PodUpdateContract + 2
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
