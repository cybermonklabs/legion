package supervise

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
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

func TestATaskRetryInANewSessionWhoseForgetIsRefusedKeepsTheSessionAndTheStop(t *testing.T) {
	t.Parallel()
	const stoppedAt, startsAt = 40, 41
	stopped := func(t *testing.T) (*harness, *notify.Holder) {
		t.Helper()
		h := newHarness(t)
		h.upOn(session)
		holder := &notify.Holder{Session: "ses_other", State: notify.StateLive, Epoch: 5, Side: notify.RoleService}
		h.deps.RoleHolder = func(context.Context, string) (notify.Holder, error) { return *holder, nil }
		h.deps.StopRow = func(context.Context) (int64, error) { return stoppedAt, nil }
		h.store.setHold(sessionID(session), clearTaker)
		h.restart()
		h.must(RequestStop{Claim: h.token, By: AskedByOperator})
		return h, holder
	}
	retryOf := func(h *harness, fresh bool) TaskRetry {
		c := h.claim()
		return TaskRetry{Generation: c.Generation, StoppedRow: c.StoppedStartRow, Stopped: c.StopHolds(), Fresh: fresh, By: AskedByOperator,
			StartRow: func(_ context.Context, token claim.Token, mark int64) (int64, error) {
				h.store.mu.Lock()
				defer h.store.mu.Unlock()
				stored := h.store.claims[token]
				if stored.StoppedStartRow != mark {
					return 0, ErrStopMoved
				}
				stored.LastStartRow = startsAt
				h.store.claims[token] = stored
				return startsAt, nil
			}}
	}
	wantStopped := func(t *testing.T, h *harness, when, recorded string) {
		t.Helper()
		for place, c := range map[string]Claim{"memory": h.claim(), "the store": h.store.load(h.token)} {
			if c.State != StateQueued || !c.StopHolds() || c.Session != recorded {
				t.Fatalf("%s %s holds the claim %s on session %q, stopped: %t (stop mark %d, last start row %d); want it queued on %q and stopped",
					when, place, c.State, c.Session, c.StopHolds(), c.StoppedStartRow, c.LastStartRow, recorded)
			}
		}
	}
	wantStarted := func(t *testing.T, h *harness, recorded, abandoned string) {
		t.Helper()
		for place, c := range map[string]Claim{"memory": h.claim(), "the store": h.store.load(h.token)} {
			if c.State != StateQueued || c.StopHolds() || c.LastStartRow != startsAt || c.Session != recorded || c.Abandoned.Session != abandoned {
				t.Fatalf("after the retry %s holds the claim %s on session %q, abandoned %q, stopped: %t, last start row %d; want it queued on %q, abandoned %q, past its stop at row %d",
					place, c.State, c.Session, c.Abandoned.Session, c.StopHolds(), c.LastStartRow, recorded, abandoned, startsAt)
			}
		}
	}
	wantRefused := func(t *testing.T, h *harness, err error) {
		t.Helper()
		var refused *RefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrForgetWaitsForRole) {
			t.Fatalf("the retry = %v, want the refusal of a clear that waits for the role", err)
		}
		if got := h.store.epochs[string(h.token)]; got != 6 {
			t.Fatalf("the epoch seen for the role is %d after the refused clear, want the newer holder's 6", got)
		}
	}

	t.Run("a newer holder seen between the question and the write", func(t *testing.T) {
		h, holder := stopped(t)
		wantStopped(t, h, "UNKNOWN: before the retry", session)
		h.store.epochRead = func() { h.store.epochs[string(h.token)], h.store.epochRead = 6, nil }
		wantRefused(t, h, h.m.PrepareTaskRetry(h.ctx, retryOf(h, true)))
		wantStopped(t, h, "after the refused retry", session)

		holder.Epoch = 6
		if err := h.m.PrepareTaskRetry(h.ctx, retryOf(h, true)); err != nil {
			t.Fatalf("the retry on an answer about the newer holder = %v, want it done", err)
		}
		wantStarted(t, h, "", session)
	})

	t.Run("a newer holder seen while the clear waits for the store, before a retry in the claim's own session", func(t *testing.T) {
		h, _ := stopped(t)
		h.store.fail("PutClaim", dialFailure(t))
		if err := h.m.PrepareTaskRetry(h.ctx, retryOf(h, true)); err == nil {
			t.Fatal("UNKNOWN: the retry's write landed, so no clear waits")
		}
		wantStopped(t, h, "while the store has not taken the clear", session)
		h.store.fail("PutClaim", nil)
		h.store.seenEpoch(string(h.token), 6)
		wantRefused(t, h, h.m.PrepareTaskRetry(h.ctx, retryOf(h, false)))
		wantStopped(t, h, "after the refused clear", session)

		if err := h.m.PrepareTaskRetry(h.ctx, retryOf(h, false)); err != nil {
			t.Fatalf("the next retry in the claim's own session = %v, want it done", err)
		}
		wantStarted(t, h, session, "")
	})

	t.Run("a later stop seen after the clear is answered with the session left behind", func(t *testing.T) {
		h, _ := stopped(t)
		retry := retryOf(h, true)
		startRow := retry.StartRow
		retry.StartRow = func(ctx context.Context, token claim.Token, mark int64) (int64, error) {
			h.store.mu.Lock()
			later := h.store.claims[token]
			later.StoppedStartRow = mark + 5
			h.store.claims[token] = later
			h.store.mu.Unlock()
			return startRow(ctx, token, mark)
		}
		err := h.m.PrepareTaskRetry(h.ctx, retry)
		var refused *RefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrStopMoved) || !strings.Contains(refused.Error(), "already left its recorded session "+session+" behind") {
			t.Fatalf("the retry that a later stop holds = %v, want a refusal that names the session it left behind", err)
		}
		wantStopped(t, h, "after the retry that a later stop holds", "")
	})
}
