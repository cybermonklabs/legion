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
)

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
