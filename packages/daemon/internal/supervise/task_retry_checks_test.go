package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
)

func TestATaskRetryInANewSessionMakesTheChecksOfAFreshSessionBeforeItChangesAnything(t *testing.T) {
	t.Parallel()
	queued := func(t *testing.T) *clearRig {
		r := newClearRig(t, 0)
		r.must(RequestEnd{Claim: r.token, Reason: "its turn ended"})
		if c := r.claim(); !RunsNothingState(c.State) || c.Session != r.old {
			t.Fatalf("the premise does not stand: after its end the claim is %s recording %q, want it runs nothing on %s", c.State, c.Session, r.old)
		}
		return r
	}
	retryOf := func(c Claim) TaskRetry {
		return TaskRetry{Generation: c.Generation, StoppedRow: c.StoppedStartRow, Stopped: c.StopHolds(), Fresh: true, By: AskedByOperator}
	}
	steps := func(r *clearRig) map[string]func(context.Context, TaskRetry) error {
		return map[string]func(context.Context, TaskRetry) error{"CheckTaskRetry": r.m.CheckTaskRetry, "PrepareTaskRetry": r.m.PrepareTaskRetry}
	}

	t.Run("another process holds the session and its role", func(t *testing.T) {
		r := queued(t)
		r.holder = notify.Holder{Session: r.old, State: notify.StateLive, Epoch: 7, Side: notify.RoleService}
		for name, step := range steps(r) {
			err := step(r.ctx, retryOf(r.claim()))
			var refused *RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("%s of a retry in a new session while %s holds the role on the claim's session = %v, want a refusal", name, r.holder.Side, err)
			}
			r.wantKept("after " + name + " refused the retry")
		}
	})

	t.Run("the record no longer asks the claim for its step", func(t *testing.T) {
		r := queued(t)
		ctx := Standing(r.ctx, func(context.Context) (bool, error) { return false, nil })
		for name, step := range steps(r) {
			if err := step(ctx, retryOf(r.claim())); !errors.Is(err, ErrStepLeft) {
				t.Fatalf("%s of a retry in a new session whose step left the claim = %v, want %v", name, err, ErrStepLeft)
			}
			r.wantKept("after " + name + " refused the retry")
		}
	})

	t.Run("control: nobody else holds the role and the step stands", func(t *testing.T) {
		r := queued(t)
		ctx := Standing(r.ctx, func(context.Context) (bool, error) { return true, nil })
		if err := r.m.PrepareTaskRetry(ctx, retryOf(r.claim())); err != nil {
			t.Fatalf("PrepareTaskRetry of a retry in a new session = %v, want it done", err)
		}
		if stored := r.store.load(r.token); stored.Session != "" {
			t.Fatalf("the claim still records %q after the retry in a new session, want it cleared", stored.Session)
		}
	})
}

func TestATaskRetryQueuesAnExhaustedWorkerAgainWithItsBudgetsWhole(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	c.State, c.Generation, c.Budgets.LaunchFailures = StateExhausted, 3, 4
	c.Failure, c.FailureCause, c.FailedAt = "launch failures ran out", CauseLaunchRefused, h.clock.Now()
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(h.store.load(h.token))
	if err := h.m.PrepareTaskRetry(h.ctx, TaskRetry{Generation: c.Generation, By: AskedByOperator}); err != nil {
		t.Fatalf("PrepareTaskRetry of an exhausted worker = %v, want it done", err)
	}
	if stored := h.store.load(h.token); stored.State != StateQueued || stored.Budgets.LaunchFailures != 0 || stored.Failure != "" {
		t.Fatalf("after the retry the exhausted worker is stored %s with %d failed launches and failure %q, want it queued with its budgets whole: its task's next launch starts only a queued claim",
			stored.State, stored.Budgets.LaunchFailures, stored.Failure)
	}
}
