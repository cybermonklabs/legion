package supervise

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A marked task may need a replacement outside a pod update round. The
// replacement keeps the pod and resumes the stored session. A turn already
// running keeps its process, and completing it alone does not start another.
func TestAStalePluginBelowTheUpdateContractIsRelaunchedWhenItsTurnEnds(t *testing.T) {
	t.Parallel()
	t.Run("idle, so its next task relaunches it", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract-1)
		h.reach(StateReady)
		h.m.deps.PluginContract = PodUpdateContract
		h.m.deps.PluginRelaunchable = true
		recorded := h.locator()

		h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", MinPluginContract: PodUpdateContract})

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

	t.Run("the turn is not interrupted or followed by a launch without work", func(t *testing.T) {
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

		h.must(StreamTurnEnd{Claim: h.token})

		h.wantState(StateIdle)
		h.wantCalls("Resume", 0)
	})
}

// The finished turn's task retires; it does not justify a new process after
// the worker has completed it.
func TestAStalePluginBelowTheUpdateContractKeepsItsProcessAfterItsTask(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract-2)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})
	sent := h.wantPrompts(1)
	h.m.deps.PluginContract = PodUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	h.must(StreamTurnEnd{Claim: h.token})

	h.wantState(StateIdle)
	h.wantCalls("Resume", 0)
	h.wantPrompts(len(sent))
	if p := h.claim().Pending; p != nil {
		t.Errorf("pending after the relaunch = %+v, want the finished turn's task retired, not taken back for the new process", p)
	}
}

// A claim whose process goes while its relaunch waits for the turn — it died, the operator
// suspended it, its tree closed — drops the hold with the process it was made for (letGo), so
// nothing relaunches a claim that has no process to replace, and the launch that brings it back
// installs this daemon's plugin anyway.
func TestAStalePluginBelowTheUpdateContractDropsTheHeldRelaunchWithItsProcess(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract-2)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: h.token})
	h.m.deps.PluginContract = PodUpdateContract
	h.queueRefreshWork()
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

// A held relaunch that decides nothing at the turn's end still sends the task that waited behind
// it. refreshPlugin decides the relaunch again as the claim stands then, and by then a
// registration may have recorded this daemon's own contract — the case holdStaleRelaunch's own
// rule allows — so nothing is relaunched and nothing is launching. The queued task must go then:
// the turn's end is what sends it, no relaunch is coming to send it instead, and a claim left
// holding a task nobody sends waits for an event nothing posts.
func TestAStalePluginRelaunchThatDecidesNothingStillSendsTheWaitingTask(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract-2)
	h.reach(StateIdle)
	// A turn of the agent's own holds the next task until the turn ends.
	h.advance(time.Minute)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.advance(time.Minute)
	h.m.deps.PluginContract = PodUpdateContract
	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request", MinPluginContract: PodUpdateContract})
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	if h.m.staleRelaunch == nil {
		t.Fatal("no relaunch is held for the turn")
	}
	sent := len(h.prompts())
	// The claim's process registers again, at this daemon's own contract, while its turn runs, so
	// the relaunch the turn's end re-decides has nothing left to do.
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

// An adopted process on a pod image's own plugin can repeat its registration
// at any supported grammar. No task is asking for a newer contract here.
func TestAnUnmarkedRegistrationNeedsNoInstaller(t *testing.T) {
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
			h.m.deps.NoPluginInstall = func(context.Context, Claim) (bool, error) {
				t.Error("an ordinary re-registration read the installer")
				return true, nil
			}

			h.must(RequestRegister{
				Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
				CapabilityHash: []byte("capability"), PluginContract: testCase.declared,
			})

			h.wantCalls("Resume", 0)
			c := h.claim()
			if c.Budgets != (Budgets{}) {
				t.Errorf("the registration left budgets %+v, want none charged", c.Budgets)
			}
			if c.PluginContract != testCase.declared {
				t.Errorf("PluginContract = %d, want the contract the process declared, %d", c.PluginContract, testCase.declared)
			}
		})
	}
}

// An installer lookup failure cannot authorize a send or claim the newer
// plugin is unavailable for a reason the lookup did not establish.
func TestAMarkedDeliveryWhoseInstallReadFailsStaysOwed(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract-1)
	h.reach(StateReady)
	h.m.deps.PluginContract = PodUpdateContract + 2
	h.m.deps.PluginRelaunchable = true
	const cause = "the role prober of the plan of LEGION-209: connection refused"
	var read context.Context
	h.m.deps.NoPluginInstall = func(ctx context.Context, _ Claim) (bool, error) {
		read = ctx
		if _, bounded := ctx.Deadline(); !bounded {
			t.Error("the delivery's database-backed install read has no deadline")
		}
		return false, errors.New(cause)
	}

	err := h.handle(RequestDeliver{Claim: h.token, Task: "work requiring the newer contract", MinPluginContract: PodUpdateContract + 2})
	var refused *PluginContractUnavailable
	if !errors.As(err, &refused) || refused.Registered != PodUpdateContract-1 ||
		refused.Required != PodUpdateContract+2 || !strings.Contains(err.Error(), cause) {
		t.Fatalf("deliver across failed install read = %v, want both numbers and the original error", err)
	}
	if read == nil || !errors.Is(read.Err(), context.Canceled) {
		t.Fatalf("the install read's bound was not canceled after the predicate returned: %v", read)
	}

	h.wantCalls("Resume", 0)
	h.wantPrompts(0)
	h.wantBudgets(Budgets{})
	if p := h.pending(); p.MinPluginContract != PodUpdateContract+2 || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the refused delivery did not remain owed: %+v", p)
	}
}
