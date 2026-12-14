package supervise

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// suspendedBy suspends h's idle claim with by asking.
func suspendedBy(h *harness, by SuspendSource) {
	h.t.Helper()
	h.reach(StateIdle)
	h.must(RequestSuspend{Claim: h.token, Reason: "the test suspends it", By: by})
	h.wantState(StateSuspended)
}

// Every suspension records who asked for it, and the store keeps it while the claim is suspended:
// the rule reads it after a restart as before one. A resume clears it.
func TestASuspensionRecordsItsSource(t *testing.T) {
	for _, by := range []SuspendSource{SuspendedByDaemon, SuspendedByReleased} {
		t.Run(string(by), func(t *testing.T) {
			h := newHarness(t)
			suspendedBy(h, by)
			if got := h.store.load(testToken).SuspendedBy; got != by {
				t.Fatalf("stored source %q, want %q", got, by)
			}
			h.restart()
			if got := h.claim().SuspendedBy; got != by {
				t.Fatalf("after a restart the claim records %q, want %q", got, by)
			}
			h.must(RequestResume{Claim: testToken, By: AskedByOperator})
			if got := h.store.load(testToken).SuspendedBy; got != "" {
				t.Fatalf("after the resume the store records %q, want nobody", got)
			}
		})
	}

	t.Run("exit", func(t *testing.T) {
		h := newHarnessOf(t, rootClaim())
		h.reach(StateIdle)
		h.exit()
		h.wantState(StateSuspended)
		if got := h.store.load(rootToken).SuspendedBy; got != SuspendedByExit {
			t.Fatalf("the root's exit stored %q, want exit", got)
		}
	})
}

// A suspension that names no source the machine records is a wiring error, refused before anything
// is stopped: the source is what decides whether the daemon may resume the claim and what becomes
// of its phase's task.
func TestASuspensionNamingNoSourceIsRefused(t *testing.T) {
	for _, by := range []SuspendSource{"", SuspendedByExit, "someone"} {
		t.Run(string(by), func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			if err := h.handle(RequestSuspend{Claim: testToken, By: by}); err == nil || !strings.Contains(err.Error(), "not daemon or released") {
				t.Fatalf("suspend naming %q returned %v, want it refused", by, err)
			}
			h.wantState(StateIdle)
			h.wantCalls("Suspend", 0)
		})
	}
}

// A resume, a stop and a forget of the session name who asks, as a suspension does, and one that
// names none of the three that ask them — the operator, the controller and the daemon — is a
// wiring error refused before anything is asked (askedBy).
func TestAResumeAStopAndAForgetNamingNoAskerAreRefused(t *testing.T) {
	for _, by := range []Asker{"", "someone"} {
		t.Run(string(by), func(t *testing.T) {
			h := newHarness(t)
			suspendedBy(h, SuspendedByDaemon)
			before := h.claim()
			for _, ev := range []Event{
				RequestResume{Claim: testToken, By: by},
				RequestStop{Claim: testToken, By: by},
				RequestForgetSession{Claim: testToken, Session: before.Session, By: by},
			} {
				if err := h.handle(ev); err == nil || !strings.Contains(err.Error(), "not operator, controller or daemon") {
					t.Fatalf("%T naming %q returned %v, want it refused", ev, by, err)
				}
			}
			h.wantState(StateSuspended)
			if got := h.store.load(testToken); got.SuspendedBy != SuspendedByDaemon || got.Session != before.Session {
				t.Fatalf("after the refused requests the claim is suspended by %q on session %q, want the daemon's on %q",
					got.SuspendedBy, got.Session, before.Session)
			}
			h.wantCalls("Resume", 0)
			h.wantCalls("Release", 0)
		})
	}
}

// The rule resumes every suspension the machine records: the daemon's, a root's own exit, and one
// suspended before migration 0038 recorded its source (unknown, or none), as main resumed those on
// the same triggers. (The boot's resume by rule, the one trigger main did not have, filters for
// daemon and exit itself, leaving a released claim to its role's wake: workflow's booted.)
func TestTheRuleResumesEverySuspension(t *testing.T) {
	for _, tc := range []struct {
		name    string
		suspend func(h *harness)
	}{
		{name: "the daemon's", suspend: func(h *harness) { suspendedBy(h, SuspendedByDaemon) }},
		{name: "unknown, before migration 0038", suspend: func(h *harness) {
			suspendedBy(h, SuspendedByDaemon)
			c := h.claim()
			c.SuspendedBy = SuspendedByUnknown
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				h.t.Fatal(err)
			}
			h.restart()
		}},
		{name: "an empty source", suspend: func(h *harness) {
			suspendedBy(h, SuspendedByDaemon)
			c := h.claim()
			c.SuspendedBy = ""
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				h.t.Fatal(err)
			}
			h.restart()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			tc.suspend(h)
			h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase"})
			h.wantState(StateLaunching)
			if resume := h.wantCalls("Resume", 1)[0]; resume.Spec.ResumeSessionFile != sessionFile {
				t.Errorf("resumed %+v, want the claim's own session", resume.Spec)
			}
			if lines := h.logs.lines(`msg="supervise: resuming by rule"`, `rule="it owns its issue's phase"`); len(lines) != 1 {
				t.Errorf("resume lines %q, want one naming the rule", lines)
			}
		})
	}
}

// The rule resumes nothing that is not suspended: a claim already running is left to run, and a
// failed claim, whose launch budget is spent, is relaunched only by the workflow's retry. A claim
// the rule resumes whose launch keeps failing therefore fails at its budget and stays failed.
func TestTheRuleResumesNothingButASuspendedClaim(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its phase"})
	h.wantState(StateReady)

	suspendedBy(h, SuspendedByDaemon)
	refused := errors.New("the pod was never scheduled")
	for range testLimits().LaunchFailures + 2 {
		h.rt.ScriptResume(fake.SpawnResult{Err: refused})
	}
	if err := h.handle(RequestRuleResume{Claim: testToken, Reason: "it owns its phase"}); !errors.Is(err, refused) {
		t.Fatalf("the rule's resume returned %v, want the runtime's refusal", err)
	}
	h.wantState(StateFailed)
	h.wantCalls("Resume", testLimits().LaunchFailures)
	for range 3 {
		h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its phase"})
	}
	h.wantState(StateFailed)
	h.wantCalls("Resume", testLimits().LaunchFailures)
}

// The daemon's own suspension is resumed by the workflow's task as by its start: the task is
// queued and the claim launches again in its own session.
func TestTheWorkflowsTaskResumesTheDaemonsSuspension(t *testing.T) {
	h := newHarness(t)
	suspendedBy(h, SuspendedByDaemon)
	h.must(RequestDeliver{Claim: testToken, Task: "Test it.", ID: "outbox:7", Phase: "testing", Generation: 1})
	h.wantState(StateLaunching)
	if resume := h.wantCalls("Resume", 1)[0]; resume.Spec.ResumeSessionFile != sessionFile {
		t.Errorf("resumed %+v, want the claim's own session", resume.Spec)
	}
	if got := h.claim().Pending; got == nil || got.ID != "outbox:7" {
		t.Fatalf("pending %+v, want the workflow's task queued for the resumed agent", got)
	}
}
