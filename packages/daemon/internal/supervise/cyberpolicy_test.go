package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const heldForCyberPolicyFailure = "a provider error that cannot clear ended a turn this claim's agent ran with no prompt of the daemon's: OpenAI's cyber_policy refusal of this session's content"

func failedByAnEarlierDaemon(h *harness, cause FailureCause) {
	h.t.Helper()
	c := h.store.load(h.token)
	c.State, c.Locator = StateFailed, nil
	c.FailureCause, c.Failure = cause, heldForCyberPolicyFailure
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		h.t.Fatal(err)
	}
	h.restart()
	if c := h.claim(); c.State != StateFailed || c.FailureCause != cause || c.Session != session {
		h.t.Fatalf("the claim is %s under %q recording %q, want it failed under %q with %q", c.State, c.FailureCause, c.Session, cause, session)
	}
}

func TestTheKeeperRetriesAControllerAnEarlierDaemonHeldForCyberPolicy(t *testing.T) {
	t.Parallel()
	for _, cause := range []FailureCause{CauseCyberPolicy, CauseProviderError} {
		t.Run(string(cause), func(t *testing.T) {
			h := newHarnessOf(t, controllerClaim())
			h.reach(StateIdle)
			failedByAnEarlierDaemon(h, cause)

			if err := h.handle(RequestAskedRetry{Claim: h.token, By: AskedByOperator}); !errors.Is(err, ErrRetryNotTheController) {
				t.Fatalf("the operator's retry of the controller returned %v, want ErrRetryNotTheController", err)
			}
			h.wantState(StateFailed)
			h.must(RequestRetry{Claim: h.token})
			h.wantState(StateLaunching)
			if c := h.claim(); c.Role != claim.RoleController || c.FailureCause != "" {
				t.Fatalf("the retried controller is %+v, want it launching with no failure record", c)
			}
		})
	}
}

func TestEveryRetryResumesAClaimAnEarlierDaemonHeldForCyberPolicy(t *testing.T) {
	t.Parallel()
	for _, cause := range []FailureCause{CauseCyberPolicy, CauseProviderError} {
		for _, tc := range []struct {
			name    string
			stopped bool
			retry   Event
		}{
			{"the daemon's own retry", false, RequestRetry{Claim: testToken}},
			{"the daemon's own retry of a claim an operator stopped after it failed", true, RequestRetry{Claim: testToken}},
			{"the operator's retry", false, RequestAskedRetry{Claim: testToken, By: AskedByOperator}},
			{"the controller's retry", false, RequestAskedRetry{Claim: testToken, By: AskedByController}},
		} {
			t.Run(string(cause)+": "+tc.name, func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				failedByAnEarlierDaemon(h, cause)
				if tc.stopped {
					h.must(RequestStop{Claim: h.token, By: AskedByOperator})
					h.wantState(StateQueued)
				}
				resumes, spawns := len(h.calls("Resume")), len(h.calls("Spawn"))
				h.must(tc.retry)
				h.wantState(StateLaunching)
				h.wantNoFailure()
				h.wantCalls("Resume", resumes+1)
				h.wantCalls("Spawn", spawns)
				if c := h.claim(); c.Session != session || c.Abandoned.Session != "" {
					t.Fatalf("the retried claim records session %q and abandoned %+v, want %q resumed", c.Session, c.Abandoned, session)
				}
			})
		}
	}
}

func TestARefusedAdmissionLeavesTheSessionARetryInANewSessionWouldLeaveBehind(t *testing.T) {
	t.Parallel()
	stopped := retiredClaim()
	store := &lifecycleStore{reserved: true}
	h := lifecycleHarness(t, store, stopped)
	retry := RequestAskedRetry{Claim: h.token, FreshSession: true, By: AskedByOperator}
	before := h.m.Claim()
	lines := len(h.records.of("supervise: retrying in a new session"))

	if err := h.handle(retry); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("the retry during a reserved cleanup = %v, want the reservation's wait", err)
	}
	after := h.m.Claim()
	if after.Session != before.Session || after.SessionFile != before.SessionFile || after.Abandoned.Session != "" || after.FailureCause != before.FailureCause || after.State != before.State {
		t.Fatalf("the refused retry left the live claim %s with session %q (%s), abandoned %q and cause %q; want it as it was: %s, %q (%s), nothing abandoned, %q",
			after.State, after.Session, after.SessionFile, after.Abandoned.Session, after.FailureCause,
			before.State, before.Session, before.SessionFile, before.FailureCause)
	}
	if got := h.records.of("supervise: retrying in a new session"); len(got) != lines {
		t.Errorf("the refused retry logged %d lines of a retry in a new session, want none", len(got)-lines)
	}
	if calls := len(h.rt.CallsOf("Resume")) + len(h.rt.CallsOf("Spawn")); calls != 0 {
		t.Fatalf("the refused retry started %d launches, want none", calls)
	}

	store.reserved = false
	h.must(retry)
	if c := h.m.Claim(); c.State != StateLaunching || c.Session != "" || c.Abandoned.Session != before.Session {
		t.Fatalf("the admitted retry left the claim %s with session %q and abandoned %q; want it launching in a new session, %q abandoned",
			c.State, c.Session, c.Abandoned.Session, before.Session)
	}
	if spawns := len(h.rt.CallsOf("Spawn")); spawns != 1 || len(h.rt.CallsOf("Resume")) != 0 {
		t.Fatalf("the admitted retry made %d spawns and %d resumes, want one spawn", spawns, len(h.rt.CallsOf("Resume")))
	}
}
