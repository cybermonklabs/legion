//go:build testhooks

// A role lookup judges a claim's holder by the holder's registration time (session.StateOf), and
// POST /v1/roles/set judges a claim held under the claimant's own session id by the claim's renewal
// (roleOwnSessionVerdict, store.Registry.ClaimRenewedWithin). One request writes both: the claim
// route refreshes the claimant's registration and then writes the claim, and a registration writes
// the session's entry and then renews the claims its process holds. These cases put a stall
// between the two writes, as a loaded listener does, and hold the claim route to the lookup: once
// the lookup reads the holder lapsed, another process of the holder's session is granted the role.

package main

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

// newClaimStampRig opens the rig with liveWindow as the session registry's live window, the window
// the lookup lapses a holder by and the claim route weighs a renewal against (roleClaimLiveWindow).
// Each registry's cache is waited for as ready, the gate the listener's own start runs.
func newClaimStampRig(t *testing.T, liveWindow time.Duration) *claimStampRig {
	t.Helper()
	client := setupPublishTestClient(t)
	rig := &claimStampRig{clock: &listenerClock{now: time.Now()}}
	sessionWrites := &bucketWriteProbe{after: func(write observedBucketWrite) {
		if write.kind != "Update" {
			return
		}
		if stall := time.Duration(rig.stall.Swap(0)); stall > 0 {
			rig.clock.Advance(stall)
			rig.stalls.Add(1)
		}
	}}
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1), store.WithClock(rig.clock.Now), store.WithRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the listener's registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	waitForRegistry(t, registry)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)),
		session.WithSessionClock(rig.clock.Now), session.WithSessionLiveWindow(liveWindow), session.WithSessionBucketWrap(sessionWrites.wrap))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	waitForSessions(t, sessions)
	rig.deps = holdRouteBounds(withRoleClaimDrain(t, &listenerDeps{client: client, registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, client)}))
	holdDeliveryBounds(rig.deps.delivery)
	logs := &cmdtest.LockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener log:\n%s", logs.String())
		}
	})
	logger := logging.NewWithWriter("test", logs)
	rig.set = roleSetHandler(rig.deps, "test-machine", logger)
	rig.sub = subscribeHandler(rig.deps, "test-machine", logger)
	rig.lookup = roleGetHandler(rig.deps, logger)
	return rig
}

// A process that held a role under a session id goes away without deregistering, as an Oh My Pi
// plugin reload leaves it, and another process of the same session claims the role as soon as the
// lookup reads the holder lapsed. Its claim is granted: the claim's renewal is the registration
// time the lookup lapsed, whichever write came later in the request that made them. Each case
// stalls one request between its registration's write and its claim's stamp - the claim route's
// own refresh and claim, and a heartbeat's entry write and renewal - for 1.5 s, the gap a loaded
// listener opened in the smoke, and checks that the stall fell there and that the claim's renewal
// is that request's registration time: in the heartbeat's case, 3 s after the claim, so a heartbeat
// that renewed nothing leaves the claim's own earlier time and fails the case.
func TestAHolderTheLookupReadsLapsedIsNoLongerRenewedForASameSessionClaim(t *testing.T) {
	t.Parallel()
	const (
		liveWindow = 10 * time.Second
		stall      = 1500 * time.Millisecond
		heartbeat  = 3 * time.Second
		gone       = "instance-gone-on-reload"
		reloaded   = "instance-after-reload"
	)
	for name, tc := range map[string]struct {
		slug  string
		holds func(t *testing.T, rig *claimStampRig, holder, role string)
	}{
		"the claim's write after its refresh of the claimant's registration": {"claim", func(t *testing.T, rig *claimStampRig, holder, role string) {
			registerThrough(t, rig.sub, holder, gone)
			rig.stallAfterNextSessionWrite(stall)
			rig.claimed(t, holder, role, gone)
		}},
		"a heartbeat's renewal after its registration's write": {"renewal", func(t *testing.T, rig *claimStampRig, holder, role string) {
			registerThrough(t, rig.sub, holder, gone)
			rig.claimed(t, holder, role, gone)
			rig.clock.Advance(heartbeat)
			rig.stallAfterNextSessionWrite(stall)
			registerThrough(t, rig.sub, holder, gone)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			holder, role := "ses_stamp_"+tc.slug, "stamp-reload-"+tc.slug
			rig := newClaimStampRig(t, liveWindow)
			tc.holds(t, rig, holder, role)
			if stalls := rig.stalls.Load(); stalls != 1 {
				t.Fatalf("the probe stalled %d times, want once: the case needs its stall between the registration's write and the claim's stamp", stalls)
			}
			entry, err := rig.deps.sessions.Get(holder)
			if err != nil {
				t.Fatalf("read %s's registration: %v", holder, err)
			}
			renewed := storedRoleClaim(t, rig.deps.registry, role).RenewedAt
			if renewed != entry.UpdatedAt {
				t.Errorf("%s's claim was renewed at %d, want %d, the registration time the stalled request wrote", holder, renewed, entry.UpdatedAt)
			}

			lapsed := time.UnixMilli(entry.UpdatedAt).Add(liveWindow + time.Millisecond)
			rig.clock.Advance(lapsed.Sub(rig.clock.Now()))
			if status := rig.lookupStatus(t, role); status != http.StatusNotFound {
				t.Fatalf("the lookup at %s answered %d, want 404: %s's registration is past the %s live window", lapsed.Format(time.RFC3339Nano), status, holder, liveWindow)
			}
			recorder := claimThrough(t, rig.set, holder, role, reloaded)
			if recorder.Code != http.StatusOK {
				t.Fatalf("the reloaded process's claim answered %d %s, want 200: the lookup read %s lapsed, registered at %d, so its claim, renewed at %d, must read as no longer renewed",
					recorder.Code, recorder.Body.String(), holder, entry.UpdatedAt, renewed)
			}
			if got := storedRoleClaim(t, rig.deps.registry, role).ClientInstanceID; got != reloaded {
				t.Fatalf("the claim of %s names the process %q, want the reloaded %q", role, got, reloaded)
			}
		})
	}
}

// claimStampRig is one listener's registration, role claim and role lookup routes over a registry
// and a session registry on one clock the case moves (clock), as a listener runs both on the wall
// clock. Every write to its session bucket passes a probe that, once the case has armed a stall
// (stallAfterNextSessionWrite), moves that clock on by it as soon as the next update has landed:
// the stall between a registration's write and the claim write the same request makes after it.
type claimStampRig struct {
	clock *listenerClock
	// stall is the stall armed for the next session update, in nanoseconds, and 0 for none;
	// stalls counts the stalls the probe made.
	stall  atomic.Int64
	stalls atomic.Int32
	deps   *listenerDeps
	set    http.Handler
	sub    http.Handler
	lookup http.Handler
}

// stallAfterNextSessionWrite arms a stall of d after the next update of the session bucket lands.
func (r *claimStampRig) stallAfterNextSessionWrite(d time.Duration) { r.stall.Store(int64(d)) }

// claimed is a soft claim of role under sessionID by the process instance, which the case needs
// granted.
func (r *claimStampRig) claimed(t *testing.T, sessionID, role, instance string) {
	t.Helper()
	if recorder := claimThrough(t, r.set, sessionID, role, instance); recorder.Code != http.StatusOK {
		t.Fatalf("the claim of %s under %s by %s: status %d %s, want 200", role, sessionID, instance, recorder.Code, recorder.Body.String())
	}
}

// lookupStatus is the status GET /v1/roles/<role> answers.
func (r *claimStampRig) lookupStatus(t *testing.T, role string) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.lookup.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil))
	t.Logf("GET /v1/roles/%s answered %d: %s", role, recorder.Code, recorder.Body.String())
	return recorder.Code
}
