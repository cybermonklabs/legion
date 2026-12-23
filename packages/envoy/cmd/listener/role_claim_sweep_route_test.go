package main

import (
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
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	sweepRouteOtherClaims         = 5000
	sweepRouteDegradedOtherClaims = 2000
	sweepRouteClaimsHeld          = 2
	sweepRouteCallDelay           = 10 * time.Millisecond
)

type sweepRouteRoleKV struct {
	natsgo.KeyValue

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
	testwait.Pause(sweepRouteCallDelay)
	return kv.KeyValue.Get(key)
}

func (kv *sweepRouteRoleKV) Delete(key string, opts ...natsgo.DeleteOpt) error {
	kv.deleting(key)
	return kv.KeyValue.Delete(key, opts...)
}

func (kv *sweepRouteRoleKV) deleting(key string) {
	kv.mu.Lock()
	kv.deletes[key]++
	kv.deleteTotal++
	kv.mu.Unlock()
	testwait.Pause(sweepRouteCallDelay)
}

func (kv *sweepRouteRoleKV) totals() (gets, deletes int) {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.getTotal, kv.deleteTotal
}

func (kv *sweepRouteRoleKV) callsOn(key string) (gets, deletes int) {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.gets[key], kv.deletes[key]
}

func delayRoleBucketCalls(t *testing.T, registry *store.Registry) *sweepRouteRoleKV {
	t.Helper()
	base := registryRoleKV(t, registry)
	handle := &sweepRouteRoleKV{KeyValue: base, gets: map[string]int{}, deletes: map[string]int{}}
	setRegistryRoleKV(t, registry, handle)
	t.Cleanup(func() { setRegistryRoleKV(t, registry, base) })
	return handle
}

func putSweepRouteRoleClaim(kv natsgo.KeyValue, role, holder, instance string) error {
	value, err := json.Marshal(store.RoleClaim{HolderSessionID: holder, ClaimedAt: time.Now().UnixMilli(), ClientInstanceID: instance})
	if err != nil {
		return err
	}
	_, err = kv.Put(role, value)
	return err
}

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

// Both deregistration routes answer inside the route's own budget over a role bucket of about
// 5,000 claims held by other sessions, and release the two claims their session holds.
//
// What this case turns on is the deadline: every role bucket Get and Delete takes
// sweepRouteCallDelay, so the pass over every key of the bucket that the sweep used to make cannot
// answer inside sendRequestBudget and the route answers the bus-unavailable 503 rather than its
// 204 or 200 - which is what the negative control, this file's own test run against the commit
// before the fix, reports. The call counts are asserted beside the deadline, and say the same
// thing more sharply: two Gets and two Deletes, one of each on each role the session holds and
// nothing at all on any other key, so no other session's claim was so much as read.
//
// The fixture is built once and the two cases share it, because 5,004 claims cost too much to seed
// twice. They run in order, not in parallel, since each installs a counting handle over the one
// role bucket both use. The claims are seeded after store.Open through the registry's own role
// bucket handle, so the case waits until the claim view names every one of them (RolesBySession
// counts 5,004 across all holders, each case's session holding its two) before it drives a route:
// a sweep reading a view that had not seen them would prove nothing about a bucket that holds
// them.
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
		wantBody     string
	}{
		{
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
	registry, sessions := setupSessionsTest(t, interests, live)
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{registry: registry, sessions: sessions}, "test-machine", logging.New("test"))

	roleKV := registryRoleKV(t, registry)
	for _, testCase := range cases {
		claim := store.RoleClaimRequest{SessionID: testCase.sessionID, MachineID: "test-machine", ClientInstanceID: holdingProcess, Role: testCase.onRecordRole}
		if _, err := registry.SetRoleWithPrevious(testwait.Context(t), claim); err != nil {
			t.Fatalf("claim %s for %s: %v", testCase.onRecordRole, testCase.sessionID, err)
		}
		if err := putSweepRouteRoleClaim(roleKV, testCase.viewOnlyRole, testCase.sessionID, holdingProcess); err != nil {
			t.Fatalf("seed %s's claim on %s: %v", testCase.sessionID, testCase.viewOnlyRole, err)
		}
	}
	seedingStarted := time.Now()
	seedOtherSessionsRoleClaims(t, roleKV, sweepRouteOtherClaims)
	t.Logf("seeded %d claims held by other sessions in %s", sweepRouteOtherClaims, time.Since(seedingStarted))

	wantClaims := sweepRouteOtherClaims + sweepRouteClaimsHeld*len(cases)
	viewStarted := time.Now()
	testwait.Eventually(t, "the role claim view to name every claim in the bucket", func() bool {
		held, err := registry.RolesBySession()
		if err != nil {
			return false
		}
		named := 0
		for _, roles := range held {
			named += len(roles)
		}
		if named != wantClaims {
			return false
		}
		for _, testCase := range cases {
			if len(held[testCase.sessionID]) != sweepRouteClaimsHeld {
				return false
			}
		}
		return true
	})
	t.Logf("the role claim view names all %d claims, %d of them held by a session under test, %s after the seeding finished",
		wantClaims, sweepRouteClaimsHeld*len(cases), time.Since(viewStarted))

	// Not parallel: each case installs a counting handle over the one role bucket both use
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			handle := delayRoleBucketCalls(t, registry)

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(testCase.method, testCase.path, strings.NewReader(testCase.body))
			started := time.Now()
			mux.ServeHTTP(recorder, request)
			elapsed := time.Since(started)
			gets, deletes := handle.totals()
			body := strings.TrimSpace(recorder.Body.String())
			t.Logf("%s %s answered %d in %s after %d Gets and %d Deletes on a role bucket of %d claims; body %q",
				testCase.method, testCase.path, recorder.Code, elapsed, gets, deletes, wantClaims, body)

			if elapsed >= sendRequestBudget {
				t.Fatalf("%s %s answered %d after %s, outside the route's own budget of %s: a deregistration must cost the roles its session holds, not the %d claims in the bucket",
					testCase.method, testCase.path, recorder.Code, elapsed, sendRequestBudget, wantClaims)
			}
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
				holder, err := registry.RoleHolder(role)
				if err != nil {
					t.Fatalf("read %s's holder after the deregistration: %v", role, err)
				}
				if holder != "" {
					t.Fatalf("%s is still held by %q after %s deregistered; want it unclaimed", role, holder, testCase.sessionID)
				}
			}
			readBack := httptest.NewRecorder()
			mux.ServeHTTP(readBack, httptest.NewRequest(http.MethodGet, "/v1/interests/"+testCase.sessionID, nil))
			if readBack.Code != http.StatusNotFound {
				t.Fatalf("GET /v1/interests/%s after the deregistration: status %d, body %s; want 404, the record removed",
					testCase.sessionID, readBack.Code, readBack.Body.String())
			}
		})
	}
}

// Acceptance criterion A3. A deregistration whose role claim view cannot be served costs one scan
// of the role bucket and not a read of each of its claims, and releases the two claims its
// session holds, through the real route and under the real budget that route carries.
//
// This is the degraded path, the one the issue's measurement was taken on. While that view cannot
// be served - a listener warming up, or a copy past its stale bound - every deregistration takes
// store.Registry.releaseAllRoleClaimsByScan, and the read that fallback once made per key
// answered DELETE /v1/interests/<session_id> 503 at the route's own budget. The fallback now
// reads every claim's value and revision from the one scan it already makes, so past that scan it
// sends nothing but the deletes it owes, and the same request answers 204.
//
// What this case reads that by is the counts, not a clock of its own. The route carries
// sendRequestBudget and refuses what overruns it, so a fallback that went back to a read per key
// fails the 204 below; and the Gets counted below name it outright whether or not the clock ever
// noticed. The case once asserted the elapsed time as well, over a bucket of 20,000 claims sized
// so that the old per-key read would just miss the budget, and that made its verdict a property
// of the machine: 20 of 20 executions failed in a loaded two-CPU pod, at main's head as much as
// on a branch, landing between 3.50 s and 3.54 s against 3.5 s, while CI's faster runner passed
// it (sweepRouteDegradedOtherClaims).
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
// read of the bucket can find and whose claim and revision the scan carries; and no call of either
// kind on the claims other sessions hold, which is also what says those claims are still theirs.
// Two deletes in all is the whole of what this deregistration sent the bucket past its scan. A
// read per key put back sends a Get of its own for every claim the scan delivered, which this case
// counts and refuses.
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
	registerV1Routes(mux, holdRouteBounds(&listenerDeps{registry: registry, sessions: sessions}), "test-machine", logging.New("test"))

	roleKV := registryRoleKV(t, registry)
	claimRoles(t, registry, sessionID, onRecordRole)
	if err := putSweepRouteRoleClaim(roleKV, scanOnlyRole, sessionID, ""); err != nil {
		t.Fatalf("seed %s's claim on %s: %v", sessionID, scanOnlyRole, err)
	}
	seedingStarted := time.Now()
	seedOtherSessionsRoleClaims(t, roleKV, sweepRouteDegradedOtherClaims)
	t.Logf("seeded %d claims held by other sessions in %s", sweepRouteDegradedOtherClaims, time.Since(seedingStarted))

	wantClaims := sweepRouteDegradedOtherClaims + sweepRouteClaimsHeld
	viewStarted := time.Now()
	testwait.Eventually(t, "the role claim view to name every claim in the bucket", func() bool {
		held, err := registry.RolesBySession()
		if err != nil {
			return false
		}
		named := 0
		for _, roles := range held {
			named += len(roles)
		}
		return named == wantClaims && len(held[sessionID]) == sweepRouteClaimsHeld
	})
	t.Logf("the role claim view names all %d claims, %d of them held by the session under test, %s after the seeding finished",
		wantClaims, sweepRouteClaimsHeld, time.Since(viewStarted))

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

	handle := delayRoleBucketCalls(t, registry)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodDelete, "/v1/interests/"+sessionID, nil)
	started := time.Now()
	mux.ServeHTTP(recorder, request)
	elapsed := time.Since(started)
	gets, deletes := handle.totals()
	t.Logf("DELETE /v1/interests/%s on a role claim view that cannot be served answered %d in %s, %s of the route's own %s budget, after %d Gets and %d Deletes on a role bucket of %d claims; body %q",
		sessionID, recorder.Code, elapsed.Round(time.Millisecond),
		(sendRequestBudget - elapsed).Round(time.Millisecond), sendRequestBudget,
		gets, deletes, wantClaims, strings.TrimSpace(recorder.Body.String()))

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
		holder, err := registry.RoleHolder(call.role)
		if err != nil {
			t.Fatalf("read %s's holder after the deregistration: %v", call.role, err)
		}
		if holder != "" {
			t.Fatalf("%s is still held by %q after %s deregistered; want it unclaimed", call.role, holder, sessionID)
		}
	}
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
	readBack := httptest.NewRecorder()
	mux.ServeHTTP(readBack, httptest.NewRequest(http.MethodGet, "/v1/interests/"+sessionID, nil))
	if readBack.Code != http.StatusNotFound {
		t.Fatalf("GET /v1/interests/%s after the deregistration: status %d, body %s; want 404, the record removed",
			sessionID, readBack.Code, readBack.Body.String())
	}
}
