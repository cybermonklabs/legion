package supervise

import (
	"errors"
	"strings"
	"testing"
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

func TestAnAskedRetryWhoseForgetIsRefusedKeepsTheSessionAndItsCodexHome(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token})
	before := h.claim()
	h.store.failures["PutClaim"] = &RowRefusedError{Rule: RuleSuperseded, Err: &SupersededError{Role: string(h.token), Epoch: 5, Highest: 6}}

	forgot, err := h.m.PrepareAskedRetry(h.ctx, AskedByOperator, true)
	var refused *RefusedError
	if !errors.As(err, &refused) || forgot != "" {
		t.Fatalf("the preparation left %q behind (%v), want a refusal", forgot, err)
	}
	after := h.claim()
	if after.Session != session || after.SessionRun.CodexFreshGeneration != before.SessionRun.CodexFreshGeneration ||
		after.SessionRun.CodexHomeGeneration != before.SessionRun.CodexHomeGeneration {
		t.Fatalf("the refused preparation left session %q with %+v, want %q with %+v", after.Session, after.SessionRun, session, before.SessionRun)
	}
}
