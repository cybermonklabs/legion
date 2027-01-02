package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func (h *harness) outlivesTheRefusal(before Claim, live bool) bool {
	h.t.Helper()
	c := h.claim()
	if !live {
		if c.State != StateFailed || c.FailureCause != CauseProviderError {
			h.t.Fatalf("the claim is %s with cause %q, want it failed under %q", c.State, c.FailureCause, CauseProviderError)
		}
		return false
	}
	h.wantNoFailure()
	if c.State == StateFailed || c.Session != before.Session || c.Generation != before.Generation {
		h.t.Fatalf("the claim is %s in session %q at generation %d, want it live in session %q at generation %d",
			c.State, c.Session, c.Generation, before.Session, before.Generation)
	}
	return true
}

const heldForCyberPolicyFailure = "a provider error that cannot clear ended a turn this claim's agent ran with no prompt of the daemon's: OpenAI's cyber_policy refusal of this session's content"

func failedByAnEarlierDaemon(h *harness, cause FailureCause) {
	h.t.Helper()
	h.wantState(StateFailed)
	c := h.store.load(h.token)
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
		t.Fatalf("the refused retry left the live claim %s with session %q (%s), abandoned %q, provider-error turns and cause %q; want it as it was: %s, %q (%s), nothing abandoned,, %q",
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
		t.Fatalf("the admitted retry left the claim %s with session %q, abandoned %q and provider-error turns; want it launching in a new session, %q abandoned, the run at 0",
			c.State, c.Session, c.Abandoned.Session, before.Session)
	}
	if spawns := len(h.rt.CallsOf("Spawn")); spawns != 1 || len(h.rt.CallsOf("Resume")) != 0 {
		t.Fatalf("the admitted retry made %d spawns and %d resumes, want one spawn", spawns, len(h.rt.CallsOf("Resume")))
	}
}
