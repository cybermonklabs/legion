package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func getDashboardBuildsAs(t *testing.T, handler http.Handler, credential string) (int, dashboardBuilds, string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/builds", nil)
	switch credential {
	case "cookie":
		request.Header.Set("X-Dispatch-User", "alice")
	case "bearer":
		request.Header.Set("Authorization", "Bearer agent-token")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	var body dashboardBuilds
	var raw struct {
		Live json.RawMessage `json:"live"`
	}
	if response.Code == http.StatusOK {
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", response.Body.String(), err)
		}
		if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode %s: %v", response.Body.String(), err)
		}
	}
	return response.Code, body, string(raw.Live)
}

func registerProcess(t *testing.T, database *store.Store, build string, ageSeconds float64) string {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, dashboard_build, signing_keys, heartbeat_at, schema_version, schema_creatable, owner_lock_protocol)
		values (gen_random_uuid(), $1, '{fingerprint}', now() - make_interval(secs => $2), $3, $4, $5)
		returning instance::text`, build, ageSeconds, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register a process on build %q: %v", build, err)
	}
	return instance
}

func publishBuild(t *testing.T, database *store.Store, build, entry string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `insert into dashboard_builds (build, entry, owner_lock_protocol) values ($1, $2, $3)`, build, entry, store.OwnerLockProtocol); err != nil {
		t.Fatalf("publish build %q: %v", build, err)
	}
}

func TestDashboardBuildsNamesTheEntryChunksOfTheLiveProcesses(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{dashboardEntry: "/assets/index-a.js"})
	publishBuild(t, database, "build-a", "/assets/index-a.js")
	publishBuild(t, database, "build-b", "/assets/index-b.js")
	publishBuild(t, database, "build-old", "/assets/index-old.js")
	publishBuild(t, database, "build-no-entry", "")
	b := registerProcess(t, database, "build-b", 0)
	registerProcess(t, database, "build-a", 0)
	registerProcess(t, database, "build-a", 1)
	registerProcess(t, database, "build-old", processes.LiveWindow.Seconds()+60)
	registerProcess(t, database, "build-never-published", 0)
	registerProcess(t, database, "build-no-entry", 0)
	registerProcess(t, database, "", 0)

	for _, credential := range []string{"cookie", "bearer"} {
		code, body, _ := getDashboardBuildsAs(t, handler, credential)
		if want := []string{"/assets/index-a.js", "/assets/index-b.js"}; code != http.StatusOK || body.Serving != "/assets/index-a.js" || !slices.Equal(body.Live, want) {
			t.Fatalf("as %s: %d %+v, want 200 serving /assets/index-a.js and live %q", credential, code, body, want)
		}
	}

	if _, err := database.Pool.Exec(context.Background(), `
		update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1::uuid`,
		b, processes.LiveWindow.Seconds()+1); err != nil {
		t.Fatal(err)
	}
	if code, body, _ := getDashboardBuildsAs(t, handler, "cookie"); code != http.StatusOK || !slices.Equal(body.Live, []string{"/assets/index-a.js"}) {
		t.Fatalf("after B aged out: %d %+v, want live [/assets/index-a.js]", code, body)
	}
}

func TestDashboardBuildsWithNothingLive(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	publishBuild(t, database, "build-a", "/assets/index-a.js")
	if code, body, live := getDashboardBuildsAs(t, handler, "cookie"); code != http.StatusOK || body.Serving != "" || live != "[]" {
		t.Fatalf("nothing live: %d %+v (live %s), want 200 with serving \"\" and live []", code, body, live)
	}
	if code, _, _ := getDashboardBuildsAs(t, handler, "anonymous"); code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d, want 401", code)
	}
}

func TestRetiredPageRefusesBeforeClaimingAWriteKey(t *testing.T) {
	t.Parallel()
	const (
		oldEntry = "/assets/index-old.js"
		newEntry = "/assets/index-new.js"
		key      = "retired-page-write"
	)
	handler, database, _ := newTestServer(t, testServerOptions{dashboardEntry: newEntry})
	oneSettledBuild(t, database)
	served(t, database, "build-old", 3*time.Hour, 12*time.Minute)
	firstStartedAgo(t, database, "build-new", 12*time.Minute)

	write := func(build, project, sendKey string) *httptest.ResponseRecorder {
		t.Helper()
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project,
		}, "alice")
		if build != "" {
			request.Header.Set(contracts.DispatchWebBuildHeader, build)
		}
		request.Header.Set(contracts.IdempotencyKeyHeader, `"`+sendKey+`"`)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	refused := write(oldEntry, "BUILD", key)
	if refused.Code != http.StatusGone || refusalCode(refused.Body.Bytes()) != "BUILD_RETIRED" {
		t.Fatalf("old page: got %d %s, want 410 BUILD_RETIRED", refused.Code, refused.Body.String())
	}
	if refused.Header().Get("Cache-Control") != "no-store" || refused.Header().Get(contracts.IdempotencyKeyHeader) != "" {
		t.Fatalf("old page: unexpected response headers %v", refused.Header())
	}
	if rows := countRows(t, database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 0 {
		t.Fatalf("old page: stored %d request keys, want 0", rows)
	}
	if response := write(newEntry, "BUILD", key); response.Code != http.StatusCreated {
		t.Fatalf("live page with original key: got %d %s, want 201", response.Code, response.Body.String())
	}
	if response := write("", "CLI", "headerless-write"); response.Code != http.StatusCreated {
		t.Fatalf("headerless client: got %d %s, want 201", response.Code, response.Body.String())
	}
	registerProcess(t, database, "build-old", 0)
	if response := write(oldEntry, "ROLL", "rolling-write"); response.Code != http.StatusCreated {
		t.Fatalf("old page during roll: got %d %s, want 201", response.Code, response.Body.String())
	}
}
