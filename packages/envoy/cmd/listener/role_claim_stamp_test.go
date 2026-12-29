//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

type claimStampRig struct {
	clock  *listenerClock
	stall  atomic.Int64
	stalls atomic.Int32
	deps   *listenerDeps
	set    http.Handler
	sub    http.Handler
	lookup http.Handler
}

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

func (r *claimStampRig) stallAfterNextSessionWrite(d time.Duration) { r.stall.Store(int64(d)) }

func (r *claimStampRig) claimed(t *testing.T, sessionID, role, instance string) {
	t.Helper()
	if recorder := claimThrough(t, r.set, sessionID, role, instance); recorder.Code != http.StatusOK {
		t.Fatalf("the claim of %s under %s by %s: status %d %s, want 200", role, sessionID, instance, recorder.Code, recorder.Body.String())
	}
}

func (r *claimStampRig) lookupStatus(t *testing.T, role string) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.lookup.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil))
	t.Logf("GET /v1/roles/%s answered %d: %s", role, recorder.Code, recorder.Body.String())
	return recorder.Code
}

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
