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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

const (
	sweepRouteOtherClaims         = 5000
	sweepRouteDegradedOtherClaims = 2000
	sweepRouteClaimsHeld          = 2
)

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

// If this test fails because it is brittle, delete it.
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
	registry, sessions := setupSessionsTestAt(t, testnats.URL(t), clocktest.New(time.Now()), interests, live,
		kvwatch.WithAfterFunc((&kvwatchtest.Waits{}).After))
	mux := http.NewServeMux()
	registerV1Routes(mux, holdRouteBounds(&listenerDeps{registry: registry, sessions: sessions}), "test-machine", logging.New("test"))

	roleKV := registryRoleKV(t, registry)
	for _, testCase := range cases {
		claim := store.RoleClaimRequest{SessionID: testCase.sessionID, MachineID: "test-machine", ClientInstanceID: holdingProcess, Role: testCase.onRecordRole}
		if _, _, err := registry.SetRoleWithPrevious(testwait.Context(t), claim); err != nil {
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
	awaitRoleClaimView(t, registry, wantClaims, live...)
	t.Logf("the role claim view names all %d claims, %d of them held by a session under test, %s after the seeding finished",
		wantClaims, sweepRouteClaimsHeld*len(cases), time.Since(viewStarted))

	// Not parallel: each case installs a counting handle over the one role bucket both use
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			handle := countRoleBucketCalls(t, registry)

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(testCase.method, testCase.path, strings.NewReader(testCase.body))
			started := time.Now()
			mux.ServeHTTP(recorder, request)
			elapsed := time.Since(started)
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
			if readBack.Code != http.StatusOK || !strings.Contains(readBack.Body.String(), `"topics":[]`) {
				t.Fatalf("GET /v1/interests/%s after the deregistration: status %d, body %s; want 200 with topics [], the record emptied",
					testCase.sessionID, readBack.Code, readBack.Body.String())
			}
		})
	}
}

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
	awaitRoleClaimView(t, registry, wantClaims, sessionID)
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

	handle := countRoleBucketCalls(t, registry)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodDelete, "/v1/interests/"+sessionID, nil)
	started := time.Now()
	mux.ServeHTTP(recorder, request)
	elapsed := time.Since(started)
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
	if readBack.Code != http.StatusOK || !strings.Contains(readBack.Body.String(), `"topics":[]`) {
		t.Fatalf("GET /v1/interests/%s after the deregistration: status %d, body %s; want 200 with topics [], the record emptied",
			sessionID, readBack.Code, readBack.Body.String())
	}
}
