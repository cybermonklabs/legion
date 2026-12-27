package supervise

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAnAskedRetryInANewSessionLeavesTheSessionBehindFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fresh bool
		stop  bool
		want  string
	}{
		{name: "a fresh retry of a stopped claim", fresh: true, stop: true, want: session},
		{name: "a fresh retry of a claim whose session the daemon ended", fresh: true, want: session},
		{name: "control: a retry in the claim's own session", fresh: false, stop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			if tc.stop {
				h.must(RequestStop{Claim: h.token, By: AskedByOperator})
			} else {
				h.must(RequestEnd{Claim: h.token})
			}
			h.wantState(StateQueued)

			forgot, err := h.m.PrepareAskedRetry(h.ctx, AskedByController, tc.fresh)
			if err != nil {
				t.Fatalf("prepare the retry: %v", err)
			}
			if forgot != tc.want {
				t.Fatalf("the preparation left %q behind, want %q", forgot, tc.want)
			}
			stored := h.store.load(h.token)
			if !tc.fresh {
				if stored.Session != session || stored.Abandoned.Session != "" {
					t.Fatalf("a retry in the claim's own session stored %q, abandoned %+v; want the session kept", stored.Session, stored.Abandoned)
				}
				return
			}
			if stored.Session != "" || stored.Abandoned.Session != session || !strings.Contains(stored.Abandoned.Why, "controller") {
				t.Fatalf("a fresh retry stored session %q, abandoned %+v; want no session and %s abandoned for the controller", stored.Session, stored.Abandoned, session)
			}
			h.wantState(StateQueued)
		})
	}
}

func TestAnAskedRetryInANewSessionOfARunningClaimIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)

	_, err := h.m.PrepareAskedRetry(h.ctx, AskedByOperator, true)
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.State != StateIdle {
		t.Fatalf("the preparation of a running claim = %v, want a refusal naming idle", err)
	}
	if c := h.claim(); c.Session != session {
		t.Fatalf("the refused preparation left the claim recording %q, want %q", c.Session, session)
	}
}

func TestAFreshRetryAuthorizesANewCodexHomeForEveryRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		claim Claim
	}{
		{"control: the implementer", queuedClaim()},
		{"the controller", controllerClaim()},
		{"the tester", testerClaim()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := tc.claim
			c.Generation = 7
			c.SessionRun = SessionRun{Backend: runtime.BackendCodex, CodexFreshGeneration: 7, CodexHomeGeneration: 7}
			h := newHarnessOf(t, c)

			if _, err := h.m.PrepareAskedRetry(h.ctx, AskedByOperator, true); err != nil {
				t.Fatalf("prepare the fresh retry: %v", err)
			}
			if run := h.store.load(h.token).SessionRun; run.CodexFreshGeneration != 8 || run.CodexHomeGeneration != 0 {
				t.Fatalf("the fresh retry of %s stored scope %d and home generation %d, want scope 8 with the old home retired",
					c.Role, run.CodexFreshGeneration, run.CodexHomeGeneration)
			}
		})
	}
}
