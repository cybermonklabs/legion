package supervise

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func closingHarness(t *testing.T) *harness {
	t.Helper()
	h := newBareHarness(t)
	c := queuedClaim()
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func TestAnIssueCloseRetiresTheClaimAndKeepsItsSessionForAReopen(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateRegistered, StateReady, StateWorking, StateIdle, StateQueued} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			if state == StateQueued {
				h.ended()
			} else {
				h.reach(state)
			}
			before := h.claim()
			if before.Session != session || before.SessionFile != sessionFile {
				t.Fatalf("claim %+v before the close, want its session recorded", before)
			}

			h.must(RequestIssueClose{Claim: testToken})

			released := h.wantCalls("Release", 1)[0].Released
			switch {
			case released.Claim != testToken:
				t.Errorf("released %+v, want %s", released, testToken)
			case before.Locator == nil && released.Locator != nil:
				t.Errorf("released %+v, want no locator for a claim with no process", released)
			case before.Locator != nil && (released.Locator == nil || *released.Locator != *before.Locator):
				t.Errorf("released %+v, want the process %+v", released, before.Locator)
			}
			h.wantState(StateQueued)
			if c := h.claim(); c.Session != session || c.SessionFile != sessionFile || c.Locator != nil {
				t.Errorf("claim %+v after the close, want it retired with its session, its resume path and no locator", c)
			}
			if stored := h.store.load(testToken); stored.State != StateQueued || stored.Session != session || stored.SessionFile != sessionFile {
				t.Errorf("stored %+v, want the retired claim with its session and resume path kept", stored)
			}
		})
	}
}

func TestAnIssueCloseWhoseReleaseFailsKeepsTheClaimForTheRetry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.rt.FailRelease(errBoom)

	if err := h.handle(RequestIssueClose{Claim: testToken}); err == nil {
		t.Fatal("the close succeeded, want the runtime's refusal")
	}
	h.wantState(StateIdle)
	if c := h.claim(); c.Session != session || c.SessionFile != sessionFile {
		t.Fatalf("claim %+v after the refused release, want its session kept", c)
	}

	h.rt.FailRelease(nil)
	h.must(RequestIssueClose{Claim: testToken})
	h.wantState(StateQueued)
	if c := h.claim(); c.Session != session || c.SessionFile != sessionFile {
		t.Fatalf("claim %+v after the retried close, want its session kept", c)
	}
}

func TestASecondCloseOfAnEndedClaimChangesNothingAnyoneSees(t *testing.T) {
	t.Parallel()
	h := closingHarness(t)
	h.reach(StateIdle)
	idle := h.store.load(testToken)
	h.must(RequestTreeClose{Claim: testToken})
	h.wantState(StateQueued)
	ended := h.store.load(testToken)
	if reflect.DeepEqual(ended, idle) {
		t.Fatalf("control: the tree close left the stored row as it was, %+v: the comparison below could not fail", ended)
	}
	if ended.Session != session || ended.SessionFile != sessionFile {
		t.Fatalf("stored %+v after the tree close, want its session kept", ended)
	}

	for _, close := range []string{"the issue close", "a second issue close"} {
		h.must(RequestIssueClose{Claim: testToken})
		h.wantState(StateQueued)
		if stored := h.store.load(testToken); !reflect.DeepEqual(stored, ended) {
			t.Fatalf("stored %+v after %s of the ended claim, want the row it was, %+v", stored, close, ended)
		}
	}
}

func TestAReopenedClaimResumesTheSessionItKept(t *testing.T) {
	t.Parallel()
	h := closingHarness(t)
	h.reach(StateIdle)
	h.must(RequestIssueClose{Claim: testToken})
	h.restart()

	h.must(RequestRetry{Claim: testToken})

	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	if last := h.lastStartCall(); last.Method != "Resume" || last.Spec.ResumeSessionFile != sessionFile {
		t.Errorf("the relaunch was %s %+v, want a resume of %s", last.Method, last.Spec, sessionFile)
	}
	if built := h.specs.last(t); built.Session != session || built.SessionFile != sessionFile {
		t.Errorf("the relaunch was built for %+v, want the session it kept whole", built)
	}
}

func TestAReopenedClaimWhoseSessionTheStoreLostStartsFreshAndReportsIt(t *testing.T) {
	t.Parallel()
	var reported []string
	h := newBareHarness(t)
	h.deps.SessionLost = func(_ Claim, _ SessionLoss, detail string) { reported = append(reported, detail) }
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateIdle)
	h.must(RequestIssueClose{Claim: testToken})
	h.rt.ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: the issue's volume went with its pod", testToken, runtime.ErrSessionFileMissing)})

	h.must(RequestRetry{Claim: testToken})

	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	spawn := h.wantCalls("Spawn", 2)[1]
	if spawn.Spec.ResumeSessionFile != "" {
		t.Errorf("the fresh start is %+v, want it to resume nothing", spawn.Spec)
	}
	if c := h.claim(); c.Session != "" || c.SessionFile != "" {
		t.Errorf("claim %+v after the lost session, want it recording none", c)
	}
	if built := h.specs.last(t); built.SessionLost != SessionLossGone {
		t.Error("the fresh agent's spec was built for a claim that does not know its session was lost")
	}
	if len(reported) != 1 || !strings.Contains(reported[0], session) {
		t.Fatalf("the loss was reported %v, want it told once and naming the session", reported)
	}
	h.wantBudgets(Budgets{})
}

func TestARetrospectiveWakeDoesNotReplaceAnUnavailableConversation(t *testing.T) {
	t.Parallel()
	h := closingHarness(t)
	h.reach(StateIdle)
	h.must(RequestIssueClose{Claim: testToken})
	before := h.claim()
	h.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	_ = h.m.Handle(h.ctx, RequestRetry{Claim: testToken, Start: StartWork{
		ResumeSession: before.Session,
		RetroCloseAt:  h.clock.Now(),
	}})
	h.m.Wait()
	h.wantCalls("Resume", 1)
	h.wantCalls("Spawn", 1)
	h.wantBudgets(Budgets{})
	if after := h.claim(); after.Session != before.Session || after.SessionFile != before.SessionFile || after.Locator != nil {
		t.Fatalf("the refused resume replaced %s or started a process: %+v", before.Session, after)
	}
}

func TestAnUnstartedTreeCloseLeavesAClaimAStartHasRunAgainst(t *testing.T) {
	t.Parallel()
	t.Run("unstarted: retired", func(t *testing.T) {
		h := newHarness(t)
		if !h.claim().Unstarted() {
			t.Fatalf("the queued claim is not unstarted: %+v", h.claim())
		}
		h.must(RequestTreeClose{Claim: testToken, IfUnstarted: true})
		h.wantState(StateQueued)
	})
	t.Run("a start has run against it since: left alone", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		if h.claim().Unstarted() {
			t.Fatal("a ready claim reads as unstarted")
		}
		h.must(RequestTreeClose{Claim: testToken, IfUnstarted: true})
		h.wantState(StateReady)
	})
}
