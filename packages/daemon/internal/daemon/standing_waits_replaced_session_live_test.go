package daemon

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAWaitOfAReplacedSessionLeavesTheReads asks a fresh session for worker a of an imported issue while its
// retained step run wait stands. The fresh session leaves a's session behind, so the wait no longer applies:
// record.WaitEndCause gives "fresh session". While the runtime holds the launch of the new session, the claim
// records no session and the wait's stored row has no end yet, and no read shows the wait. After the new
// launch registers its own session, no read shows it either. The retained wait of worker b, on its own claim,
// stays shown throughout.
func TestAWaitOfAReplacedSessionLeavesTheReads(t *testing.T) {
	t.Parallel()
	r := newStandingWaitRig(t)
	a, b := r.startWork("a"), r.startWork("b")
	runs := r.seedLegacyRuns(a, b)
	now := time.Now().UTC().Truncate(time.Second)
	replaced := r.declareRetained(a, runs["a"], "retained-replaced-a", now.Add(40*time.Minute))
	kept := r.declareRetained(b, runs["b"], "retained-kept-b", now.Add(50*time.Minute))
	r.stageReceipt()
	r.wantStanding("before the fresh session", store.SavedTaskLaunch{}, nil, []standingRetained{replaced, kept})

	token, left := a.request.ClaimToken, a.request.SessionID
	wantGone := func(when string, open bool) {
		t.Helper()
		stands := func(at string) {
			t.Helper()
			if stored := r.storedDeclaration(replaced.id); open && (stored.EndedAt != nil || stored.Session != left) {
				t.Fatalf("%s, %s the run of task a stores %+v, want %s open in the session %s, so that the reads judge it themselves",
					when, at, stored, replaced.id, left)
			}
		}
		why := "was declared by the session " + left + ", which the fresh session left behind (" + when + ")"
		stands("before the reads")
		for _, read := range r.structuredReads() {
			r.wantAbsent(read, replaced.id, why)
			r.wantRetained(read, kept)
			if len(read.waits) != 1 {
				t.Fatalf("%s: %s shows the waits %v, want only %s; body %s", when, read.name, waitIDs(read.waits), kept.id, read.body)
			}
		}
		plain := r.readLegionPlain()
		r.wantPlainAbsent(plain, replaced.id, why)
		r.wantPlainRetained(plain, kept)
		stands("after the reads")
	}

	held, release := make(chan struct{}), make(chan struct{})
	var holding atomic.Bool
	hold := func(ctx context.Context) error {
		if calls := r.rt.Calls(); len(calls) == 0 || calls[len(calls)-1].Spec.Claim != token || holding.Swap(true) {
			return nil
		}
		close(held)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.rt.OnSpawn, r.rt.OnResume = hold, hold
	released := sync.OnceFunc(func() { close(release) })
	t.Cleanup(released)
	launched := r.askRetry(a, api.RetryRequest{FreshSession: true}, http.StatusOK, http.StatusAccepted)
	testwait.Receive(t, "the runtime to hold the launch of the fresh session of "+string(token), (<-chan struct{})(held))
	if c, found, err := r.built.store.ReadClaim(r.ctx, token); err != nil || !found || c.Session != "" {
		t.Fatalf("the claim %s records the session %q (found %t, error %v) while the runtime holds its fresh launch, want none",
			token, c.Session, found, err)
	}
	wantGone("while the runtime holds the launch of the fresh session", true)

	released()
	session := left + "-fresh"
	r.connectAs(a.task, r.nextLaunch(a, launched), session)
	if c, found, err := r.built.store.ReadClaim(r.ctx, token); err != nil || !found || c.Session != session {
		t.Fatalf("the claim %s records the session %q (found %t, error %v) after the fresh launch registered, want %s",
			token, c.Session, found, err, session)
	}
	wantGone("after the fresh session registered", false)
}
