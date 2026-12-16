package supervise

import (
	"errors"
	"strings"
	"testing"
)

// A retry a person or the controller asks in a new session leaves the claim's recorded session
// behind before the workflow's restart is written (PrepareAskedRetry), so no start the restart
// raises, nor any other start of the claim, can find that session still recorded and resume it: the
// session goes to the claim's abandoned record, naming who asked, the decision is persisted, and
// the call answers the session it left. A retry in the claim's own session (fresh false) keeps the
// session. The claim must run nothing when the decision is made: a claim that started between the
// caller's read and the lock is refused, with nothing changed.
func TestAnAskedRetryInANewSessionLeavesTheSessionBehindFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fresh bool
		state ClaimState
		want  string
	}{
		{name: "a fresh retry of a stopped claim", fresh: true, state: StateRetired, want: session},
		{name: "a fresh retry of a claim whose session the daemon ended", fresh: true, state: StateQueued, want: session},
		{name: "control: a retry in the claim's own session", fresh: false, state: StateRetired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			switch tc.state {
			case StateRetired:
				h.must(RequestStop{Claim: h.token, By: AskedByOperator})
			case StateQueued:
				h.must(RequestEnd{Claim: h.token})
			}
			h.wantState(tc.state)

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
			h.wantState(tc.state)
		})
	}
}

// The decision is made under the claim's lock against the claim as it stands then: a claim that
// runs a process is refused, its session kept.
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
