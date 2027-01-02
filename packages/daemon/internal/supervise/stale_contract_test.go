package supervise

import (
	"fmt"
	"testing"
)

func TestAStalePluginBelowTheUpdateContractIsRelaunchedWhenItsTurnEnds(t *testing.T) {
	t.Parallel()
	t.Run("idle, so it is relaunched at once", func(t *testing.T) {
		h := updateHarness(t, podUpdateContract-1)
		h.reach(StateReady)
		h.m.deps.PluginContract = podUpdateContract
		recorded := h.locator()

		h.must(StalePlugin{Claim: h.token, Trigger: "boot"})

		h.wantState(StateLaunching)
		h.wantPrompts(0)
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
	})

	t.Run("in a turn, so it is relaunched once that turn ends", func(t *testing.T) {
		h := updateHarness(t, podUpdateContract-1)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
		h.must(StreamTurnStart{Claim: h.token})
		h.m.deps.PluginContract = podUpdateContract

		h.must(StalePlugin{Claim: h.token, Trigger: "boot"})

		if got := h.claim().State; got != StateWorking {
			t.Fatalf("the claim is %s while its worker runs a turn, want it left %s: ending that turn throws away whatever the worker had not pushed, and a worker below this contract cannot be asked to push first",
				got, StateWorking)
		}
		h.wantCalls("Resume", 0)
		if p := h.pending(); p.Interrupted {
			t.Errorf("the task was taken back as interrupted while its turn still runs: %+v", p)
		}

		h.must(StreamTurnEnd{Claim: h.token})

		h.wantState(StateLaunching)
		h.wantCalls("Resume", 1)
		if c := h.claim(); c.PluginRelaunchFor != podUpdateContract {
			t.Errorf("PluginRelaunchFor after the turn ended = %d, want this daemon's %d", c.PluginRelaunchFor, podUpdateContract)
		}
	})

	t.Run("the reconnected shim replays the end of a turn a restart left open", func(t *testing.T) {
		h := restartStalePluginTurn(t)
		if err := restoredTurnPrecondition(h, h.m.restoredTurn); err != nil {
			t.Fatal(err)
		}
		holdStalePluginForTurn(h)

		if err := h.handle(StreamHello{Claim: h.token, Generation: h.generation(), TurnEnds: true}); err != nil {
			t.Fatalf("the reconnected shim's hello = %v, want nil", err)
		}
		if err := checkRestoredTurnProgress(h, StateWorking, 0); err != nil {
			t.Fatal(err)
		}

		h.mustQuiet(StreamTurnEnd{Claim: h.token, Generation: h.generation(), Number: 1})

		if err := checkRestoredTurnProgress(h, StateLaunching, 1); err != nil {
			t.Fatal(err)
		}
		if c := h.claim(); c.PluginRelaunchFor != podUpdateContract {
			t.Errorf("PluginRelaunchFor after the turn ended = %d, want this daemon's %d", c.PluginRelaunchFor, podUpdateContract)
		}
	})

	t.Run("earlier question precondition is false before relaunch", func(t *testing.T) {
		h := restartStalePluginTurn(t)
		if err := restoredTurnPrecondition(h, h.m.askFirst); err == nil {
			t.Fatal("the restored-turn check accepted the earlier question precondition")
		}
	})

	t.Run("early replacement violates the open-turn check", func(t *testing.T) {
		h := restartStalePluginTurn(t)
		holdStalePluginForTurn(h)
		h.must(StreamHello{Claim: h.token, Generation: h.generation(), TurnEnds: true})
		h.m.mu.Lock()
		err := h.m.relaunchStale(h.ctx, WakePluginRefresh, "control")
		h.m.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		h.wantCalls("Resume", 1)
		if err := checkRestoredTurnProgress(h, StateWorking, 0); err == nil {
			t.Fatal("the open-turn check accepted a real early replacement")
		}
	})

	t.Run("omitted replacement violates the turn-end check", func(t *testing.T) {
		h := restartStalePluginTurn(t)
		holdStalePluginForTurn(h)
		h.must(StreamHello{Claim: h.token, Generation: h.generation(), TurnEnds: true})
		h.m.mu.Lock()
		h.m.staleRelaunch = nil
		h.m.mu.Unlock()
		h.mustQuiet(StreamTurnEnd{Claim: h.token, Generation: h.generation(), Number: 1})
		if err := checkRestoredTurnProgress(h, StateLaunching, 1); err == nil {
			t.Fatal("the turn-end check accepted an omitted replacement")
		}
	})
}

func restartStalePluginTurn(t *testing.T) *harness {
	t.Helper()
	h := updateHarness(t, podUpdateContract-1)
	h.reach(StateIdle)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.restart()
	h.wantState(StateWorking)
	return h
}

func restoredTurnPrecondition(h *harness, restored bool) error {
	if resumes := len(h.calls("Resume")); !restored || resumes != 0 {
		return fmt.Errorf("restored turn = %t, Resume calls = %d; want the open turn before any Resume", restored, resumes)
	}
	return nil
}

func checkRestoredTurnProgress(h *harness, wantState ClaimState, wantResumes int) error {
	if state, resumes := h.state(), len(h.calls("Resume")); state != wantState || resumes != wantResumes {
		return fmt.Errorf("state = %s, Resume calls = %d; want %s and %d", state, resumes, wantState, wantResumes)
	}
	return nil
}

func holdStalePluginForTurn(h *harness) {
	h.t.Helper()
	h.m.deps.PluginContract = podUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "boot"})
	if h.m.staleRelaunch == nil {
		h.t.Fatal("no relaunch is held for the turn")
	}
}

func TestAStalePluginBelowTheUpdateContractRetiresTheFinishedTaskBeforeItRelaunches(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, podUpdateContract-2)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})
	sent := h.wantPrompts(1)
	h.m.deps.PluginContract = podUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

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
