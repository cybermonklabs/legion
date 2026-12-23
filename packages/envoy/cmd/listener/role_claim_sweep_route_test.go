// The deregistration routes release the role claims their session holds, and they find those
// claims without reading the role bucket key by key: from the session's interest record and from
// the role claim view, which makes no bucket call, or, while that view cannot be served, from one
// scan of the bucket (store.Registry.releaseAllRoleClaimsByScan). internal/store's
// role_claim_sweep_test.go proves that on the store's own surface. These cases prove it on the
// route, through the listener's own mux, and read what a request cost the bucket from its counted
// Gets and Deletes (sweepRouteRoleKV).
//
// TestBothDeregistrationRoutesAnswerInsideTheRouteBudgetOverARoleBucketOfFiveThousandOtherSessionsClaims
// drives both real callers of store.Registry.Remove with no topics - DELETE
// /v1/interests/<session_id> (adminInterestsHandler) and POST /v1/interests/unsubscribe with an
// empty topic list, which packages/claude-envoy/scripts/smoke-clear-rebind.sh uses - over a role
// bucket holding about 5,000 claims held by other sessions. Each case's session holds two claims
// of its own, one per way a deregistration can find a claim: the role its interest record names,
// which POST /v1/roles/set leaves there, and a role the record does not name, which only the claim
// view names. Both are released by one release of the two sources' roles together
// (releaseAllRoleClaims), so a case written with the record's role alone would pass with no view
// sweep at all. Both claims name the process holding them (holdingProcess), and the unsubscribe
// states that process: a release frees only the claims of the process it states, and a claim that
// names no process is freed by nothing but the DELETE's force.
//
// TestADeregistrationOnARoleClaimViewThatCannotBeServedCostsOneScanAndNotAReadPerClaim drives the
// DELETE over a role bucket of about 2,000 claims with the role claim view held where it cannot be
// served, which is the state a listener warming up, or one whose copy has fallen past its stale
// bound, serves deregistrations in.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// sweepRouteOtherClaims is how many claims held by sessions other than the ones under test
	// the role bucket holds while the routes are driven: the bucket a deregistration must not pay
	// for, at the order of the fleet's role count.
	sweepRouteOtherClaims = 5000
	// sweepRouteDegradedOtherClaims is sweepRouteOtherClaims for the case that holds the role
	// claim view where it cannot be served. That case's verdict is the counts - one scan, one Get,
	// one Delete per claim the session holds - which do not depend on the bucket's size, so the
	// size keeps the case's seeding and its scan short.
	sweepRouteDegradedOtherClaims = 2000
	// sweepRouteClaimsHeld is how many claims each case's own session holds: the role its
	// interest record names and the role only the claim view names.
	sweepRouteClaimsHeld = 2
)

// sweepRouteRoleKV is the role bucket's legacy handle with every Get and Delete counted, per key
// and in total. It is how these cases read what a request cost the bucket: the counts name each
// key the request read or deleted through the registry's role handle, so a sweep that read
// another session's claim fails on its count.
//
// The counters are the only state a call writes and they are guarded, because the calls run on
// the goroutines bus.BoundedOn makes while the test reads the counts on its own, which -race would
// otherwise report.
type sweepRouteRoleKV struct {
	natsgo.KeyValue
	base bus.KeyValue

	mu          sync.Mutex
	gets        map[string]int
	deletes     map[string]int
	getTotal    int
	deleteTotal int
}

func (kv *sweepRouteRoleKV) Get(key string) (natsgo.KeyValueEntry, error) {
	kv.mu.Lock()
	kv.gets[key]++
	kv.getTotal++
	kv.mu.Unlock()
	return kv.KeyValue.Get(key)
}

func (kv *sweepRouteRoleKV) Delete(key string, opts ...natsgo.DeleteOpt) error {
	kv.deleting(key)
	return kv.KeyValue.Delete(key, opts...)
}

// deleting counts a delete of key through this handle (Delete, DeleteWithHeader) or its jetstream
// twin (sweepRouteRoleJS).
func (kv *sweepRouteRoleKV) deleting(key string) {
	kv.mu.Lock()
	kv.deletes[key]++
	kv.deleteTotal++
	kv.mu.Unlock()
}

func (kv *sweepRouteRoleKV) DeleteWithHeader(ctx context.Context, key string, revision uint64, header natsgo.Header) error {
	kv.deleting(key)
	return kv.base.DeleteWithHeader(ctx, key, revision, header)
}

// totals is how many Gets and Deletes the role bucket has taken through this handle.
func (kv *sweepRouteRoleKV) totals() (gets, deletes int) {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.getTotal, kv.deleteTotal
}

// callsOn is how many Gets and Deletes key has taken through this handle.
func (kv *sweepRouteRoleKV) callsOn(key string) (gets, deletes int) {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.gets[key], kv.deletes[key]
}

// countRoleBucketCalls puts a counting handle over registry's role bucket for the length of one
// case and puts the bucket's own handle back when that case ends, so the case that follows counts
// only its own request's calls. The swap is role_kv_reach_test.go's, the way this package already
// reaches the registry's role handle; the seeding below runs through the handle taken here, before
// the counting one is installed, so no fixture write is counted as a request's.
func countRoleBucketCalls(t *testing.T, registry *store.Registry) *sweepRouteRoleKV {
	t.Helper()
	var (
		previous bus.KeyValue
		handle   *sweepRouteRoleKV
	)
	swapRegistryRoleHandle(t, registry, func(base bus.KeyValue) bus.KeyValue {
		previous = base
		handle = &sweepRouteRoleKV{KeyValue: base.Legacy(), base: base, gets: map[string]int{}, deletes: map[string]int{}}
		return bus.NewKeyValue(handle, base.WatchHandle(), base.Streams())
	})
	t.Cleanup(func() {
		swapRegistryRoleHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return previous })
	})
	return handle
}

// putSweepRouteRoleClaim stores role's claim naming holder, and instance as the process holding it
// (none where instance is empty), as a claim POST /v1/roles/set wrote reads from the bucket. It
// returns its error rather than failing the test, because the pool below calls it from goroutines
// of its own. Its ClaimedAt is read from the wall clock, at or ahead of the clock the registries
// these cases open stand on (setupSessionsTest), and nothing these cases run weighs a claim's age.
func putSweepRouteRoleClaim(kv natsgo.KeyValue, role, holder, instance string) error {
	value, err := json.Marshal(store.RoleClaim{HolderSessionID: holder, ClaimedAt: time.Now().UnixMilli(), ClientInstanceID: instance})
	if err != nil {
		return err
	}
	_, err = kv.Put(role, value)
	return err
}

// seedOtherSessionsRoleClaims stores count claims straight into the role bucket, each role held by
// a session of its own and none of them a session under test: the claims a deregistration must not
// read. The puts run from a bounded pool of goroutines for the clock alone - 5,002 sequential puts
// measured 3.61 s in this pod - and the first failure any of them met fails the test on the test's
// own goroutine.
func seedOtherSessionsRoleClaims(t *testing.T, kv natsgo.KeyValue, count int) {
	t.Helper()
	const workers = 32
	pending := make(chan string)
	var (
		pool         sync.WaitGroup
		failed       sync.Once
		firstFailure error
	)
	for range workers {
		pool.Add(1)
		go func() {
			defer pool.Done()
			for role := range pending {
				if err := putSweepRouteRoleClaim(kv, role, "ses_holder_of_"+role, ""); err != nil {
					failed.Do(func() { firstFailure = err })
				}
			}
		}()
	}
	for i := range count {
		pending <- fmt.Sprintf("sweep-route-other-%05d", i)
	}
	close(pending)
	pool.Wait()
	if firstFailure != nil {
		t.Fatalf("seed the role bucket with %d claims held by other sessions: %v", count, firstFailure)
	}
}

// awaitRoleClaimView waits through the shared wait (testwait.Until) until the role claim view
// names want claims across all holders and each of sessions holds sweepRouteClaimsHeld of them:
// a sweep reading a view that had not seen the seeded claims would prove nothing about a bucket
// that holds them. The wait ends on that fact or at the test's give-up, with no bound of its own,
// since the view takes in every seeded claim first, which a loaded machine slows. A give-up prints
// the view's last answer, a refusal included.
func awaitRoleClaimView(t *testing.T, registry *store.Registry, want int, sessions ...string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the role claim view to name all %d claims in the bucket", want), func() (string, bool) {
		held, err := registry.RolesBySession()
		if err != nil {
			return fmt.Sprintf("RolesBySession refused: %v", err), false
		}
		named := 0
		for _, roles := range held {
			named += len(roles)
		}
		reading := fmt.Sprintf("names %d claims", named)
		holds := named == want
		for _, sessionID := range sessions {
			reading += fmt.Sprintf("; %s holds %d", sessionID, len(held[sessionID]))
			holds = holds && len(held[sessionID]) == sweepRouteClaimsHeld
		}
		return reading, holds
	})
}

// Both deregistration routes release the two claims their session holds over a role bucket of
// about 5,000 claims held by other sessions, at the cost of one Get and one Delete per claim held.
//
// The verdict is the call counts: two Gets and two Deletes, one of each on each role the session
// holds and none through the counting handle on any other key. A sweep that read the bucket key
// by key sends a Get for each of the 5,004 claims, which the counts refuse. No clock decides the
// verdict. The routes' budgets are held on a clock nothing moves (holdRouteBounds). The role claim
// watcher's scheduled read is held too (kvwatchtest.Waits keeps it unfired), while the view goes
// on following the bucket through its watch: each scheduled read is a whole read of the bucket,
// during which the view stops following it, and a view that has not followed for its stale bound
// refuses, which sends a deregistration to the scan fallback and its other counts. A whole read
// of 5,004 claims that a loaded machine slowed past that bound would decide the verdict.
//
// The fixture is built once and the two cases share it, because 5,004 claims cost too much to seed
// twice. They run in order, not in parallel, since each installs a counting handle over the one
// role bucket both use. The claims are seeded after store.Open through the registry's own role
// bucket handle, so the case waits until the claim view names every one of them, each case's
// session holding its two (awaitRoleClaimView), before it drives a route.
func TestBothDeregistrationRoutesAnswerInsideTheRouteBudgetOverARoleBucketOfFiveThousandOtherSessionsClaims(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.sweep-route"
	cases := []struct {
		name         string
		sessionID    string
		onRecordRole string
		viewOnlyRole string
		method       string
		path         string
		body         string
		wantStatus   int
		// wantBody is the answer's body with its trailing newline trimmed, empty where the answer
		// carries none.
		wantBody string
	}{
		{
			// The route the 503 was measured on: adminInterestsHandler's Remove(ctx, id, nil).
			name:         "DELETE of a session's interests",
			sessionID:    "ses_sweep_route_delete",
			onRecordRole: "sweep-route-delete-on-record",
			viewOnlyRole: "sweep-route-delete-view-only",
			method:       http.MethodDelete,
			path:         "/v1/interests/ses_sweep_route_delete",
			wantStatus:   http.StatusNoContent,
			wantBody:     "",
		},
		{
			// The other caller of Remove with no topics, which smoke-clear-rebind.sh drives: an
			// unsubscribe whose request names no topic clears the session's interests and the role
			// claims of the process it states, and answers the topics it removed - none.
			name:         "POST /v1/interests/unsubscribe with an empty topic list",
			sessionID:    "ses_sweep_route_unsubscribe",
			onRecordRole: "sweep-route-unsubscribe-on-record",
			viewOnlyRole: "sweep-route-unsubscribe-view-only",
			method:       http.MethodPost,
			path:         "/v1/interests/unsubscribe",
			body:         `{"session_id":"ses_sweep_route_unsubscribe","client_instance_id":"` + holdingProcess + `"}`,
			wantStatus:   http.StatusOK,
			wantBody:     `{"removed":[]}`,
		},
	}

	interests := map[string][]string{}
	live := make([]string, 0, len(cases))
	for _, testCase := range cases {
		interests[testCase.sessionID] = []string{topic}
		live = append(live, testCase.sessionID)
	}
	registry, sessions := setupSessionsTestAt(t, testnats.URL(t), clocktest.New(time.Now()), interests, live,
		kvwatch.WithAfterFunc((&kvwatchtest.Waits{}).After))
	mux := http.NewServeMux()
	// The routes are registered as main registers them, so each request goes through the mux and
	// the handler the listener serves rather than a handler built for the test. consumers is nil,
	// as it is in every test that builds the deps without session delivery: the unsubscribe
	// route's refollow answers nothing for a session with no consumer.
	registerV1Routes(mux, holdRouteBounds(&listenerDeps{registry: registry, sessions: sessions}), "test-machine", logging.New("test"))

	roleKV := registryRoleKV(t, registry)
	for _, testCase := range cases {
		claim := store.RoleClaimRequest{SessionID: testCase.sessionID, MachineID: "test-machine", ClientInstanceID: holdingProcess, Role: testCase.onRecordRole}
		if _, _, err := registry.SetRoleWithPrevious(testwait.Context(t), claim); err != nil {
			t.Fatalf("claim %s for %s: %v", testCase.onRecordRole, testCase.sessionID, err)
		}
		// The view-only claim is written straight to the bucket, so the session's interest record
		// never names this role and the pass over that record cannot release it: the claim view is
		// the only place the deregistration can learn the session holds it.
		if err := putSweepRouteRoleClaim(roleKV, testCase.viewOnlyRole, testCase.sessionID, holdingProcess); err != nil {
			t.Fatalf("seed %s's claim on %s: %v", testCase.sessionID, testCase.viewOnlyRole, err)
		}
	}
	// The clock readings of the seeding and of the view's fill are for the log lines alone: no
	// verdict reads them.
	seedingStarted := time.Now()
	seedOtherSessionsRoleClaims(t, roleKV, sweepRouteOtherClaims)
	t.Logf("seeded %d claims held by other sessions in %s", sweepRouteOtherClaims, time.Since(seedingStarted))

	wantClaims := sweepRouteOtherClaims + sweepRouteClaimsHeld*len(cases)
	viewStarted := time.Now()
	awaitRoleClaimView(t, registry, wantClaims, live...)
	t.Logf("the role claim view names all %d claims, %d of them held by a session under test, %s after the seeding finished",
		wantClaims, sweepRouteClaimsHeld*len(cases), time.Since(viewStarted))

	// Not parallel: each case installs a counting handle over the one role bucket both use
	// (countRoleBucketCalls), so each counts only its own request's calls.
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			handle := countRoleBucketCalls(t, registry)

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(testCase.method, testCase.path, strings.NewReader(testCase.body))
			// The request's elapsed time is read for the log line alone.
			started := time.Now()
			mux.ServeHTTP(recorder, request)
			elapsed := time.Since(started)
			// The counts are read before anything else this case does touches the bucket, so they
			// are the request's own calls and no later read's.
			gets, deletes := handle.totals()
			body := strings.TrimSpace(recorder.Body.String())
			t.Logf("%s %s answered %d in %s after %d Gets and %d Deletes on a role bucket of %d claims; body %q",
				testCase.method, testCase.path, recorder.Code, elapsed, gets, deletes, wantClaims, body)

			if recorder.Code != testCase.wantStatus {
				t.Fatalf("%s %s: status %d, body %s; want %d", testCase.method, testCase.path, recorder.Code, recorder.Body.String(), testCase.wantStatus)
			}
			if body != testCase.wantBody {
				t.Fatalf("%s %s answered body %q, want %q", testCase.method, testCase.path, body, testCase.wantBody)
			}
			if gets != sweepRouteClaimsHeld || deletes != sweepRouteClaimsHeld {
				t.Fatalf("%s %s made %d Gets and %d Deletes on a role bucket of %d claims; want %d of each, one per role the session holds",
					testCase.method, testCase.path, gets, deletes, wantClaims, sweepRouteClaimsHeld)
			}
			for _, role := range []string{testCase.onRecordRole, testCase.viewOnlyRole} {
				if roleGets, roleDeletes := handle.callsOn(role); roleGets != 1 || roleDeletes != 1 {
					t.Fatalf("role %s, which %s holds, took %d Gets and %d Deletes; want one of each",
						role, testCase.sessionID, roleGets, roleDeletes)
				}
				// The claim itself, read from the bucket: the role is nobody's now, so the next
				// claimant can take it. A sweep that answered 204 and left the claim behind is the
				// leak the deregistration exists to prevent.
				holder, err := registry.RoleHolder(role)
				if err != nil {
					t.Fatalf("read %s's holder after the deregistration: %v", role, err)
				}
				if holder != "" {
					t.Fatalf("%s is still held by %q after %s deregistered; want it unclaimed", role, holder, testCase.sessionID)
				}
			}
			// The interests are gone with the claims: a request naming no topic removes the whole
			// record, which the route reports as the 404 a session with no record earns.
			readBack := httptest.NewRecorder()
			mux.ServeHTTP(readBack, httptest.NewRequest(http.MethodGet, "/v1/interests/"+testCase.sessionID, nil))
			if readBack.Code != http.StatusNotFound {
				t.Fatalf("GET /v1/interests/%s after the deregistration: status %d, body %s; want 404, the record removed",
					testCase.sessionID, readBack.Code, readBack.Body.String())
			}
		})
	}
}

// A deregistration whose role claim view cannot be served costs one scan of the role bucket and
// not a read of each of its claims, and releases the two claims its session holds, through the
// real route with that route's budgets held.
//
// While that view cannot be served - a listener warming up, or a copy past its stale bound - every
// deregistration takes store.Registry.releaseAllRoleClaimsByScan, which reads every claim's value
// and revision from the one scan it makes, so past that scan it sends nothing but the deletes it
// owes.
//
// The verdict is the counts, not a clock: the route's budgets are held (holdRouteBounds), and a
// fallback that read the bucket per key sends a Get for every claim the scan delivered, which the
// counts refuse.
//
// What holds the view unready is refuseRoleClaimView: it stops the watcher that feeds the view and
// puts in its place one that was never started, which has completed no read of its bucket and so
// cannot be served (kvwatch.Watcher.Servable). Nothing here starts it, so
// store.Registry.RoleViewErr refuses from before the request until the case ends, and the case
// asserts that refusal before it drives the route, as internal/store's own fallback cases do: a
// view that answered would take the view sweep instead and this case would prove nothing about
// the scan. The view is left to name every seeded claim first and only then refused, so the
// fallback is taken for that refusal alone, over a view that had seen the whole bucket rather
// than one still filling.
//
// The call counts: one Get and one Delete on the role the session's interest record names, which
// the deregistration releases from that record before it falls back to the scan
// (releaseAllRoleClaims); one Delete and no Get on the role the record does not name, which only a
// read of the bucket can find and whose claim and revision the scan carries; and no Get or Delete
// through the counting handle on the claims other sessions hold. Two deletes in all is the whole of
// what this deregistration sent the bucket past its scan.
//
// The fixture is seeded once for the whole function, as the one above is. The seeding runs
// through the registry's own role bucket handle before the counting one is installed, so no
// fixture write is counted as the request's.
func TestADeregistrationOnARoleClaimViewThatCannotBeServedCostsOneScanAndNotAReadPerClaim(t *testing.T) {
	t.Parallel()
	const (
		sessionID    = "ses_sweep_route_degraded"
		topic        = "notifications.team.sweep-route-degraded"
		onRecordRole = "sweep-route-degraded-on-record"
		scanOnlyRole = "sweep-route-degraded-scan-only"
	)
	registry, sessions := setupSessionsTest(t, map[string][]string{sessionID: {topic}}, []string{sessionID})
	mux := http.NewServeMux()
	// The route is registered as main registers it, so the request goes through the mux and the
	// handler the listener serves rather than one built for the test. Its budgets are held on a
	// clock nothing moves (holdRouteBounds): the counts below are this case's verdict, and a scan
	// a loaded machine slows is not refused for it.
	registerV1Routes(mux, holdRouteBounds(&listenerDeps{registry: registry, sessions: sessions}), "test-machine", logging.New("test"))

	roleKV := registryRoleKV(t, registry)
	claimRoles(t, registry, sessionID, onRecordRole)
	// The second claim is written straight to the bucket, so the session's interest record never
	// names this role and the pass over that record cannot release it: the scan is the only place
	// this deregistration can learn the session holds it.
	if err := putSweepRouteRoleClaim(roleKV, scanOnlyRole, sessionID, ""); err != nil {
		t.Fatalf("seed %s's claim on %s: %v", sessionID, scanOnlyRole, err)
	}
	// The clock readings of the seeding and of the view's fill are for the log lines alone: no
	// verdict reads them.
	seedingStarted := time.Now()
	seedOtherSessionsRoleClaims(t, roleKV, sweepRouteDegradedOtherClaims)
	t.Logf("seeded %d claims held by other sessions in %s", sweepRouteDegradedOtherClaims, time.Since(seedingStarted))

	wantClaims := sweepRouteDegradedOtherClaims + sweepRouteClaimsHeld
	viewStarted := time.Now()
	awaitRoleClaimView(t, registry, wantClaims, sessionID)
	t.Logf("the role claim view names all %d claims, %d of them held by the session under test, %s after the seeding finished",
		wantClaims, sweepRouteClaimsHeld, time.Since(viewStarted))

	// From here the view cannot be served, and nothing in this case makes it servable again.
	refuseRoleClaimView(t, registry)
	viewErr := registry.RoleViewErr()
	if viewErr == nil {
		t.Fatal("the role claim view can still be served, so the deregistration would take the view sweep and this case would prove nothing about the fallback")
	}
	if !errors.Is(viewErr, store.ErrRoleViewNotReady) {
		t.Fatalf("the role claim view refuses with %v, want ErrRoleViewNotReady: the fallback runs on that refusal and no other", viewErr)
	}
	if _, err := registry.RolesHeldBy(sessionID); !errors.Is(err, store.ErrRoleViewNotReady) {
		t.Fatalf("the view answered %s's roles with %v, want ErrRoleViewNotReady: the sweep reads the roles from here", sessionID, err)
	}

	handle := countRoleBucketCalls(t, registry)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodDelete, "/v1/interests/"+sessionID, nil)
	// The request's elapsed time is read for the log line alone.
	started := time.Now()
	mux.ServeHTTP(recorder, request)
	elapsed := time.Since(started)
	// The counts are read before anything else this case does touches the bucket, so they are the
	// request's own calls and no later read's.
	gets, deletes := handle.totals()
	t.Logf("DELETE /v1/interests/%s on a role claim view that cannot be served answered %d in %s after %d Gets and %d Deletes on a role bucket of %d claims; body %q",
		sessionID, recorder.Code, elapsed.Round(time.Millisecond), gets, deletes, wantClaims, strings.TrimSpace(recorder.Body.String()))

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("DELETE /v1/interests/%s: status %d, body %s; want 204", sessionID, recorder.Code, recorder.Body.String())
	}
	if gets != 1 || deletes != sweepRouteClaimsHeld {
		t.Fatalf("DELETE /v1/interests/%s made %d Gets and %d Deletes on a role bucket of %d claims; want the one Get the record's own role costs and %d Deletes, one per claim the session holds",
			sessionID, gets, deletes, wantClaims, sweepRouteClaimsHeld)
	}
	for _, call := range []struct {
		role              string
		wantGets, wantDel int
		how               string
	}{
		{onRecordRole, 1, 1, "the pass over the session's interest record reads the claim and deletes it"},
		{scanOnlyRole, 0, 1, "the scan carries the claim, so the fallback sends the delete alone"},
	} {
		if roleGets, roleDeletes := handle.callsOn(call.role); roleGets != call.wantGets || roleDeletes != call.wantDel {
			t.Fatalf("role %s, which %s holds, took %d Gets and %d Deletes; want %d and %d: %s",
				call.role, sessionID, roleGets, roleDeletes, call.wantGets, call.wantDel, call.how)
		}
		// The claim itself, read from the bucket: the role is nobody's now, so the next claimant
		// can take it. A fallback that answered 204 and left the claim behind is the leak the
		// deregistration exists to prevent.
		holder, err := registry.RoleHolder(call.role)
		if err != nil {
			t.Fatalf("read %s's holder after the deregistration: %v", call.role, err)
		}
		if holder != "" {
			t.Fatalf("%s is still held by %q after %s deregistered; want it unclaimed", call.role, holder, sessionID)
		}
	}
	// The other sessions' claims are still theirs. The two deletes above already say the counting
	// handle took no other delete, and these read three of the seeded claims back - the first, one
	// in the middle and the last - through the handle the seeding used, so a scan that released
	// what it walked over would be caught at the record rather than at the count.
	for _, i := range []int{0, sweepRouteDegradedOtherClaims / 2, sweepRouteDegradedOtherClaims - 1} {
		role := fmt.Sprintf("sweep-route-other-%05d", i)
		entry, err := roleKV.Get(role)
		if err != nil {
			t.Fatalf("read %s, held by another session, after the deregistration: %v", role, err)
		}
		claim, err := store.DecodeRoleClaim(entry.Value())
		if err != nil {
			t.Fatalf("decode %s's claim after the deregistration: %v", role, err)
		}
		if claim.HolderSessionID != "ses_holder_of_"+role {
			t.Fatalf("%s is held by %q after %s deregistered; want its own holder %q",
				role, claim.HolderSessionID, sessionID, "ses_holder_of_"+role)
		}
	}
	// The interests are gone with the claims: a request naming no topic removes the whole record,
	// which the route reports as the 404 a session with no record earns.
	readBack := httptest.NewRecorder()
	mux.ServeHTTP(readBack, httptest.NewRequest(http.MethodGet, "/v1/interests/"+sessionID, nil))
	if readBack.Code != http.StatusNotFound {
		t.Fatalf("GET /v1/interests/%s after the deregistration: status %d, body %s; want 404, the record removed",
			sessionID, readBack.Code, readBack.Body.String())
	}
}
