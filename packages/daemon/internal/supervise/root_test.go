package supervise

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheRegistrationDeadlineRetiresARootThroughSuspendNeverRelease(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.launch()
	alive := h.locator()

	h.advance(deadline)

	if suspends := h.wantCalls("Stop", 1); suspends[0].Locator != alive {
		t.Errorf("suspended %+v, want the root's live process", suspends[0].Locator)
	}
	h.wantCalls("Release", 0)
	h.wantCalls("Spawn", 2)
	h.wantState(StateLaunching)
}

func TestAStopOfARootsArchitectReleasesItAsAWorkersStopDoes(t *testing.T) {
	for _, by := range []Asker{AskedByController, AskedByOperator} {
		t.Run(string(by), func(t *testing.T) {
			h := newHarnessOf(t, rootClaim())
			h.reach(StateIdle)
			releases := len(h.calls("Release"))

			h.must(RequestStop{Claim: rootToken, By: by})

			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if got := len(h.calls("Release")); got != releases+1 {
				t.Fatalf("the root after a stop by the %s was released %d times, want once", by, got-releases)
			}
			if c := h.claim(); c.State != StateQueued || c.Locator != nil || c.Session != session {
				t.Fatalf("the root after a stop by the %s is %s with process %+v and session %q, want queued with no process and its session kept",
					by, c.State, c.Locator, c.Session)
			}
		})
	}
}

func TestARootClaimsExitReleasesItAndKeepsItsSession(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateRegistered, StateReady, StateWorking, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarnessOf(t, rootClaim())
			h.reach(state)
			loc := h.locator()

			h.must(RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"})

			wantReleasedAt(t, h, rootToken, loc)
			h.wantCalls("Stop", 0)
			h.wantState(StateQueued)
			c := h.claim()
			if c.Locator != nil || c.Session != session || c.SessionFile != sessionFile || h.clock.Live() != 0 {
				t.Errorf("claim %+v with %d timers armed, want no locator, the session kept, and nothing armed", c, h.clock.Live())
			}
			if stored := h.store.load(rootToken); stored.State != StateQueued || stored.Locator != nil {
				t.Errorf("stored %+v, want the release persisted", stored)
			}

			h.must(RequestSpawn{Claim: rootToken, Exempt: true})
			if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != loc || resume.Spec.ResumeSessionFile != sessionFile {
				t.Errorf("resumed %+v waiting out %+v, want the session after the released incarnation", resume.Spec, resume.Previous)
			}
		})
	}
}

func TestARootExitWhoseReleaseFailsStillEndsIt(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.reach(StateIdle)
	loc := h.locator()
	h.rt.FailRelease(errBoom)

	h.must(RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"})

	h.wantState(StateQueued)
	if stored := h.store.load(rootToken); stored.State != StateQueued || stored.Locator != nil || stored.CapabilityHash != nil {
		t.Errorf("stored %+v, want the root ended with no process and no capability", stored)
	}
	if lines := h.logs.lines("release", errBoom.Error()); len(lines) != 1 {
		t.Errorf("logged %v, want the failed release named once", lines)
	}
	h.rt.FailRelease(nil)
	h.must(RequestSpawn{Claim: rootToken, Exempt: true})
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != loc {
		t.Errorf("resumed waiting out %+v, want the exited process %+v", resume.Previous, loc)
	}
}

func TestARootsExitRetiresItsPhasesUnconfirmedTask(t *testing.T) {
	t.Parallel()
	for _, failRelease := range []bool{false, true} {
		name := "release ok"
		if failRelease {
			name = "release fails"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarnessOf(t, rootClaim())
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: rootToken, Task: "the task", Phase: phase.Implementing})
			h.wantPrompts(1)
			if stored, ok := h.store.delivery(rootToken); !ok || stored.DeliveredAt.IsZero() || !stored.ConfirmedAt.IsZero() {
				t.Fatalf("stored delivery %+v (ok=%v), want it acknowledged and unconfirmed", stored, ok)
			}
			if failRelease {
				h.rt.FailRelease(errBoom)
			}

			h.must(RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"})

			h.wantState(StateQueued)
			if p := h.claim().Pending; p != nil {
				t.Errorf("pending %+v, want the unconfirmed task retired with the root's exit", p)
			}
			if d, ok := h.store.delivery(rootToken); ok {
				t.Errorf("stored delivery %+v, want it retired", d)
			}
		})
	}
}

func TestALaunchAfterAFailedRootExitAndRefusedResumesWaitsOutTheExitedProcess(t *testing.T) {
	t.Parallel()
	afterRefusedExit := func(t *testing.T) (*harness, runtime.Locator) {
		t.Helper()
		h := newHarnessOf(t, rootClaim())
		h.reach(StateIdle)
		exited := h.locator()
		h.rt.FailRelease(errBoom)
		h.must(RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"})
		h.wantState(StateQueued)
		return h, exited
	}
	t.Run("the old release must be confirmed", func(t *testing.T) {
		h, exited := afterRefusedExit(t)
		if err := h.handle(RequestSpawn{Claim: rootToken, Exempt: true}); !errors.Is(err, errBoom) {
			t.Fatalf("start returned %v, want the runtime's release refusal", err)
		}
		h.wantCalls("Resume", 0)
		if err := h.fireNow(TimerRelaunch); !errors.Is(err, errBoom) {
			t.Fatalf("scheduled start returned %v, want the runtime's release refusal", err)
		}
		h.wantCalls("Resume", 0)
		h.wantBudgets(Budgets{})
		h.wantNoFailure()

		h.rt.FailRelease(nil)
		if err := h.fireNow(TimerRelaunch); err != nil {
			t.Fatalf("start after the confirmed release: %v", err)
		}
		for i, call := range h.wantCalls("Release", 4) {
			if loc := call.Released.Locator; loc == nil || *loc != exited {
				t.Errorf("release %d addressed %+v, want the exited process %+v", i+1, loc, exited)
			}
		}
		resume := h.wantCalls("Resume", 1)[0]
		if resume.Previous == nil || *resume.Previous != exited || resume.Spec.ResumeSessionFile != sessionFile {
			t.Errorf("resumed %+v for %q, want the exited process %+v and the recorded session",
				resume.Previous, resume.Spec.ResumeSessionFile, exited)
		}
		h.wantCalls("Spawn", 1)
		h.wantBudgets(Budgets{})
	})
	t.Run("the runtime refuses to resume after release", func(t *testing.T) {
		h, exited := afterRefusedExit(t)
		h.rt.FailRelease(nil)
		still := errors.New("previous incarnation still running")
		h.rt.ScriptResume(fake.SpawnResult{Err: still}, fake.SpawnResult{Err: still}, fake.SpawnResult{Err: still})
		if err := h.handle(RequestSpawn{Claim: rootToken, Exempt: true}); !errors.Is(err, still) {
			t.Fatalf("resume returned %v, want the runtime's refusal", err)
		}
		if got := h.state(); IsGone(got) {
			t.Fatalf("the root architect whose resumes ran past the launch failure limit is %s, want it not ended: an architect spends no launch budget", got)
		}
		h.wantNoFailure()
		h.wantCalls("Resume", 3)

		h.advance(time.Hour)

		resumes := h.wantCalls("Resume", 4)
		for i, resume := range resumes {
			if resume.Previous == nil || *resume.Previous != exited || resume.Spec.ResumeSessionFile != sessionFile {
				t.Errorf("resume %d waited out %+v for %q, want the exited process %+v and the recorded session",
					i+1, resume.Previous, resume.Spec.ResumeSessionFile, exited)
			}
		}
		h.wantCalls("Spawn", 1)
	})
}

func TestTreeCloseReleasesAnExitedRootWithNoLocator(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.reach(StateIdle)
	h.must(RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"})
	h.wantState(StateQueued)
	h.wantCalls("Release", 1)

	h.must(RequestTreeClose{Claim: rootToken})

	if released := h.wantCalls("Release", 2)[1].Released; released.Claim != rootToken || released.Locator != nil {
		t.Errorf("the close released %+v, want %s with no locator", released, rootToken)
	}
	h.wantState(StateQueued)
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
			h.wantState(StateQueued)
		})
	}
}

func TestARegisteredRootCanBeSuspendedAndResumed(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.reach(StateRegistered)
	loc := h.locator()

	h.must(RequestEnd{Claim: rootToken})

	if suspend := h.wantCalls("Stop", 1)[0]; suspend.Locator != loc {
		t.Errorf("suspended %+v, want the registered process %+v", suspend.Locator, loc)
	}
	h.wantState(StateQueued)
	if stored := h.store.load(rootToken); stored.State != StateQueued || stored.CapabilityHash != nil || stored.Session != session {
		t.Errorf("stored %+v, want it suspended with its capability revoked and its session kept", stored)
	}

	h.must(RequestSpawn{Claim: rootToken, Exempt: true})
	if resume := h.wantCalls("Resume", 1)[0]; resume.Spec.ResumeSessionFile != sessionFile || resume.Previous == nil || *resume.Previous != loc {
		t.Errorf("resumed %+v, want the recorded session after the suspended process", resume)
	}
}
