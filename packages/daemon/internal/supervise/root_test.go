package supervise

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestTheRegistrationDeadlineRetiresARootThroughSuspendNeverRelease(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.launch()
	alive := h.locator()

	h.advance(deadline)

	if suspends := h.wantCalls("Suspend", 1); suspends[0].Locator != alive {
		t.Errorf("suspended %+v, want the root's live process", suspends[0].Locator)
	}
	h.wantCalls("Release", 0)
	h.wantCalls("Spawn", 2)
	h.wantState(StateLaunching)
}

func TestARootClaimsExitSuspendsIt(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateRegistered, StateReady, StateWorking, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarnessOf(t, rootClaim())
			h.reach(state)
			loc := h.locator()

			h.must(RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"})

			if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != loc {
				t.Errorf("suspended %+v, want %+v", suspend.Locator, loc)
			}
			h.wantCalls("Release", 0)
			h.wantState(StateSuspended)
			c := h.claim()
			if c.Locator != nil || c.Session != session || c.SessionFile != sessionFile || h.clock.Live() != 0 {
				t.Errorf("claim %+v with %d timers armed, want no locator, the session kept, and nothing armed", c, h.clock.Live())
			}
			if stored := h.store.load(rootToken); stored.State != StateSuspended || stored.Locator != nil {
				t.Errorf("stored %+v, want the suspension persisted", stored)
			}

			h.must(RequestResume{Claim: rootToken, By: SuspendedByOperator})
			if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != loc || resume.Spec.ResumeSessionFile != sessionFile {
				t.Errorf("resumed %+v waiting out %+v, want the session after the suspended incarnation", resume.Spec, resume.Previous)
			}
		})
	}
}

func TestARootExitWhoseSuspendFailsStillSuspendsIt(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.reach(StateIdle)
	loc := h.locator()
	h.rt.FailSuspend(errBoom)

	h.must(RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"})

	h.wantState(StateSuspended)
	if stored := h.store.load(rootToken); stored.State != StateSuspended || stored.Locator != nil || stored.CapabilityHash != nil {
		t.Errorf("stored %+v, want the root suspended with no process and no capability", stored)
	}
	if lines := h.logs.lines("suspend", errBoom.Error()); len(lines) != 1 {
		t.Errorf("logged %v, want the failed suspension named once", lines)
	}
	h.rt.FailSuspend(nil)
	h.must(RequestResume{Claim: rootToken, By: SuspendedByOperator})
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != loc {
		t.Errorf("resumed waiting out %+v, want the exited process %+v", resume.Previous, loc)
	}
}

func TestARootsExitRetiresItsPhasesUnconfirmedTask(t *testing.T) {
	t.Parallel()
	for _, failSuspend := range []bool{false, true} {
		name := "suspend ok"
		if failSuspend {
			name = "suspend fails"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarnessOf(t, rootClaim())
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: rootToken, Task: "the task", Phase: phase.Implementing})
			h.wantPrompts(1)
			if stored, ok := h.store.delivery(rootToken); !ok || stored.DeliveredAt.IsZero() || !stored.ConfirmedAt.IsZero() {
				t.Fatalf("stored delivery %+v (ok=%v), want it acknowledged and unconfirmed", stored, ok)
			}
			if failSuspend {
				h.rt.FailSuspend(errBoom)
			}

			h.must(RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"})

			h.wantState(StateSuspended)
			if p := h.claim().Pending; p != nil {
				t.Errorf("pending %+v, want the unconfirmed task retired with the root's exit", p)
			}
			if d, ok := h.store.delivery(rootToken); ok {
				t.Errorf("stored delivery %+v, want it retired", d)
			}
		})
	}
}

func TestARetryAfterAFailedRootExitAndRefusedResumesWaitsOutTheExitedProcess(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.reach(StateIdle)
	exited := h.locator()
	h.rt.FailSuspend(errBoom)
	h.must(RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"})
	h.wantState(StateSuspended)
	still := errors.New("previous incarnation still running")
	h.rt.ScriptResume(fake.SpawnResult{Err: still}, fake.SpawnResult{Err: still}, fake.SpawnResult{Err: still})
	if err := h.handle(RequestResume{Claim: rootToken, By: SuspendedByOperator}); !errors.Is(err, still) {
		t.Fatalf("resume returned %v, want the runtime's refusal", err)
	}
	h.wantState(StateFailed)
	h.advance(time.Hour)

	h.must(RequestRetry{Claim: rootToken})

	resumes := h.wantCalls("Resume", 4)
	for i, resume := range resumes {
		if resume.Previous == nil || *resume.Previous != exited || resume.Spec.ResumeSessionFile != sessionFile {
			t.Errorf("resume %d waited out %+v for %q, want the exited process %+v and the recorded session",
				i+1, resume.Previous, resume.Spec.ResumeSessionFile, exited)
		}
	}
	h.wantCalls("Spawn", 1)
}

func TestTreeCloseReleasesASuspendedRootWithNoLocator(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.reach(StateIdle)
	h.must(RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"})
	h.wantState(StateSuspended)

	h.must(RequestTreeClose{Claim: rootToken})

	wantReleasedWithNoLocator(t, h, rootToken)
	h.wantState(StateRetired)
}

func TestTreeCloseReleasesALiveRoot(t *testing.T) {
	t.Parallel()
	for _, state := range liveStates {
		t.Run(string(state), func(t *testing.T) {
			h := newHarnessOf(t, rootClaim())
			h.reach(state)
			loc := h.locator()

			h.must(RequestTreeClose{Claim: rootToken})

			if released := h.wantCalls("Release", 1)[0].Released; released.Claim != rootToken || released.Locator == nil || *released.Locator != loc {
				t.Errorf("released %+v, want %s at %+v", released, rootToken, loc)
			}
			h.wantState(StateRetired)
		})
	}
}

func TestAStopThatIsNotTheTreesCloseNeverRetiresItsRoot(t *testing.T) {
	t.Parallel()
	const (
		refused   = "stop refused: the tree's root claim ends only when its tree closes; "
		closeIt   = "; no workflow issue backs its tree, so legion claims close ends it"
		suspendIt = refused + "suspend it to stop its process" + closeIt
		booting   = refused + "suspend it to stop its process once its agent has registered" + closeIt
		nothing   = refused + "no process of this claim is running" + closeIt
	)
	wantRefused := func(t *testing.T, h *harness, state ClaimState, want string) {
		t.Helper()
		before := h.claim()
		err := h.handle(RequestStop{Claim: rootToken, By: SuspendedByOperator})
		if !errors.Is(err, ErrRootStop) || err.Error() != want {
			t.Fatalf("stop of a root in %s returned %v, want ErrRootStop saying %q", state, err, want)
		}
		h.wantCalls("Release", 0)
		h.wantState(state)
		if after := h.claim(); !reflect.DeepEqual(after.Locator, before.Locator) || after.Generation != before.Generation {
			t.Errorf("claim %+v after the refused stop, want it unchanged from %+v", after, before)
		}
		if stored := h.store.load(rootToken); stored.State != state {
			t.Errorf("stored state %s, want %s", stored.State, state)
		}
	}
	for state, want := range map[ClaimState]string{
		StateQueued: nothing, StateSuspended: nothing,
		StateLaunching: booting, StateShimConnected: booting,
		StateRegistered: suspendIt, StateReady: suspendIt, StateWorking: suspendIt, StateIdle: suspendIt,
	} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarnessOf(t, rootClaim())
			h.reach(state)
			wantRefused(t, h, state, want)
		})
	}
	t.Run(string(StateLaunchUncertain), func(t *testing.T) {
		uncertain := rootClaim()
		uncertain.State = StateLaunchUncertain
		h := newHarnessOf(t, uncertain)
		wantRefused(t, h, StateLaunchUncertain, nothing)
	})
	t.Run(string(StateFailed), func(t *testing.T) {
		h := newHarnessOf(t, rootClaim())
		h.reach(StateReady)
		for range 3 {
			h.observe(runtime.Gone)
		}
		h.wantState(StateFailed)
		wantRefused(t, h, StateFailed, nothing)
	})
	t.Run("a workflow issue's tree", func(t *testing.T) {
		h := newBareHarness(t)
		h.deps.TreeClosable = func(context.Context, Claim) (bool, error) { return false, nil }
		root := rootClaim()
		h.token = root.Token
		if err := h.store.PutClaim(h.ctx, root); err != nil {
			t.Fatal(err)
		}
		h.start(root)
		h.reach(StateReady)
		wantRefused(t, h, StateReady, refused+"suspend it to stop its process")
	})
	t.Run("an unreadable tree", func(t *testing.T) {
		h := newBareHarness(t)
		h.deps.TreeClosable = func(context.Context, Claim) (bool, error) { return false, errors.New("store down") }
		root := rootClaim()
		h.token = root.Token
		if err := h.store.PutClaim(h.ctx, root); err != nil {
			t.Fatal(err)
		}
		h.start(root)
		h.reach(StateReady)
		if err := h.handle(RequestStop{Claim: rootToken, By: SuspendedByOperator}); err == nil || err.Error() != "stop "+string(rootToken)+": store down" {
			t.Fatalf("stop with the tree unreadable returned %v, want the stop's own failure", err)
		}
		h.wantCalls("Release", 0)
		h.wantState(StateReady)
	})
}

func TestARegisteredRootCanBeSuspendedAndResumed(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.reach(StateRegistered)
	loc := h.locator()

	h.must(RequestSuspend{Claim: rootToken, By: SuspendedByOperator})

	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != loc {
		t.Errorf("suspended %+v, want the registered process %+v", suspend.Locator, loc)
	}
	h.wantState(StateSuspended)
	if stored := h.store.load(rootToken); stored.State != StateSuspended || stored.CapabilityHash != nil || stored.Session != session {
		t.Errorf("stored %+v, want it suspended with its capability revoked and its session kept", stored)
	}

	h.must(RequestResume{Claim: rootToken, By: SuspendedByOperator})
	if resume := h.wantCalls("Resume", 1)[0]; resume.Spec.ResumeSessionFile != sessionFile || resume.Previous == nil || *resume.Previous != loc {
		t.Errorf("resumed %+v, want the recorded session after the suspended process", resume)
	}
}
