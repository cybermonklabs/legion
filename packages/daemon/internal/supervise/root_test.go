package supervise

// The tree's root claim — the architect of the issue its tree is named for: its exit and a stop
// release it as a worker's are released, with its session kept for its next start, and its
// registration deadline relaunches it without a release.

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The registration deadline relaunches the claim, so it suspends the unregistered process and never
// releases it: under a sandbox a release deletes the claim's objects, and the root issue's volume
// with them.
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

// A stop of a tree's root architect, asked by the controller or an operator, is accepted and
// releases the claim as a worker's stop does: the runtime releases its process and what it holds
// for it, and the claim is queued with its session kept for its next start. Its tree does not
// have to close first: the owner asked that a controller can stop the architect of a root parked
// in backlog, or of a done root (dispatch://INFRA-3570/comment/9310eb63-4609-47d9-ab73-acd5b9722a14).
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

// The tree root's exit releases its claim as a worker's exit does, and the claim keeps its session
// and stays resumable: the next start resumes the same session after the released process.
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

// An exit is the agent's own end, so a runtime that cannot release its process does not keep a
// finished root live, as it keeps no worker live: the error is logged and the claim ends anyway,
// its secret revoked, with the process remembered for the resume to wait out.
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

// A root's exit ends its phase, so a task still pending unconfirmed — sent and acknowledged, no
// turn started — is retired with it: the next resume starts with its new phase's task, never the
// finished one's. That holds whether or not the runtime could release the process.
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
			// A phase's task, which is what the exit retires: a task of no phase is nobody's to
			// end here (TestAnOperatorsTaskSurvivesASuspensionAndGoesOnResume).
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

// The compound failure: a root's exit whose Release fails leaves a process that may still run, the
// resumes that follow are refused while it does, and the claim fails. The retry the workflow sends
// next resumes the same session after that exited process — never with nothing to wait out, which
// on tmux would start a second agent on the session beside the first. The workflow's retry leaves
// the hour of the claim's failed launches (Claim.LaunchFailureTimes), which the refused resumes
// filled, so it comes after that hour.
func TestARetryAfterAFailedRootExitAndRefusedResumesWaitsOutTheExitedProcess(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.reach(StateIdle)
	exited := h.locator()
	h.rt.FailRelease(errBoom)
	h.must(RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"})
	h.wantState(StateQueued)
	still := errors.New("previous incarnation still running")
	h.rt.ScriptResume(fake.SpawnResult{Err: still}, fake.SpawnResult{Err: still}, fake.SpawnResult{Err: still})
	if err := h.handle(RequestSpawn{Claim: rootToken, Exempt: true}); !errors.Is(err, still) {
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

// The tree's close releases its root once more, with no locator, as it releases each queued claim
// of the tree: the root's exit released its process already, so the close has none to name.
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

// Its close releases the root from any state: whatever runs is stopped, and the claim retires.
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

// An end of its session is what stops the root's process short of its tree's close, so it is accepted as soon as
// the agent has registered: a registered agent holds a capability that mints grants and no timer
// runs on it, so a claim that could be neither stopped nor suspended there would keep that
// capability until its process died. The suspension revokes it and keeps the session to resume.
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
