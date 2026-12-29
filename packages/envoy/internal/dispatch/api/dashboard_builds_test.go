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
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func registerTestDashboard(t *testing.T, database *store.Store) {
	t.Helper()
	const build = "test-dashboard"
	publishBuild(t, database, build, currentPageBuild)
	registerProcess(t, database, build, 0)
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

func TestPublishingAssetsDoesNotReopenWritesFromARetiredPage(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{dashboardEntry: "/assets/index-new.js"})
	oneSettledBuild(t, database)
	const key = "publish-does-not-reopen"
	write := func() *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": "PUB", "name": "Published assets",
		}, "alice")
		request.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-old.js")
		request.Header.Set(contracts.IdempotencyKeyHeader, `"`+key+`"`)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if response := write(); response.Code != http.StatusGone {
		t.Fatalf("old page before asset publication: got %d %s, want 410", response.Code, response.Body.String())
	}
	// The registry write in dashboard.Publish has this effect, independently of storing its asset files.
	if _, err := database.Pool.Exec(t.Context(), `
		insert into dashboard_builds (build, entry, owner_lock_protocol) values ($1, $2, $3)
		on conflict (build) do update set last_started_at = now()`,
		"build-old", "/assets/index-old.js", store.OwnerLockProtocol,
	); err != nil {
		t.Fatalf("republish old assets: %v", err)
	}
	if response := write(); response.Code != http.StatusGone || refusalCode(response.Body.Bytes()) != "BUILD_RETIRED" {
		t.Fatalf("old page after asset publication: got %d %s, want 410 BUILD_RETIRED", response.Code, response.Body.String())
	}
	if rows := countRows(t, database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 0 {
		t.Fatalf("asset publication let the retired page claim %d keys, want 0", rows)
	}
}

func TestAWriteFromAnotherPageBuildWaitsWhenItsRegistryVerdictIsUnavailable(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{dashboardEntry: "/assets/index-new.js"})
	oneSettledBuild(t, database)
	const key = "unknown-page-build"
	write := func(build string) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": "MISS", "name": "Missing registry verdict",
		}, "alice")
		if build != "" {
			request.Header.Set(contracts.DispatchWebBuildHeader, build)
		}
		request.Header.Set(contracts.IdempotencyKeyHeader, `"`+key+`"`)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if _, err := database.Pool.Exec(t.Context(), `update server_processes set heartbeat_at = now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	const oldEntry = "/assets/index-old.js"
	expectUnavailable := func(state string) {
		t.Helper()
		response := write(oldEntry)
		if response.Code != http.StatusServiceUnavailable || refusalCode(response.Body.Bytes()) != "DATABASE_UNAVAILABLE" ||
			response.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("old page with %s: got %d %s, want an uncacheable 503 DATABASE_UNAVAILABLE", state, response.Code, response.Body.String())
		}
	}
	expectUnavailable("no live registration")
	registerProcess(t, database, "build-new", 0)
	if _, err := database.Pool.Exec(t.Context(), `update dashboard_builds set entry = '' where build = 'build-new'`); err != nil {
		t.Fatal(err)
	}
	expectUnavailable("a live registration without an entry")
	if _, err := database.Pool.Exec(t.Context(), `alter table dashboard_builds rename to disconnected_dashboard_builds`); err != nil {
		t.Fatal(err)
	}
	expectUnavailable("a failed registry query")
	if rows := countRows(t, database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 0 {
		t.Errorf("missing verdict claimed %d keys, want 0", rows)
	}
	if response := write(""); response.Code != http.StatusCreated {
		t.Fatalf("headerless client while only the registry query is broken: got %d %s, want 201", response.Code, response.Body.String())
	}
}

func TestOnlyAnIssueComposerWriteCanPassFromARetiredPage(t *testing.T) {
	t.Parallel()
	const session = "s-intake-retirement"
	const oldEntry, liveEntry = "/assets/index-old.js", "/assets/index-new.js"
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		session: {capabilities: []string{"aside"}},
	}, nil)
	rig := newIntentRig(t, "TEST", listener, nil, testServerOptions{
		dashboardEntry:    liveEntry,
		newIssueSession:   session,
		controllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
	})
	runRelayBeside(t, rig.served)
	awaitSearchIntakeReader(t, rig)
	oneSettledBuild(t, rig.database)
	const key = "retired-page-message"
	write := func(build, path, key string, input any, source ...string) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodPost, path, input, "alice")
		request.Header.Set(contracts.DispatchWebBuildHeader, build)
		request.Header.Set(contracts.IdempotencyKeyHeader, `"`+key+`"`)
		for _, value := range source {
			request.Header.Add(contracts.DispatchMessageSourceHeader, value)
		}
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return response
	}
	message := "/api/v1/issues/" + rig.issue + "/messages"
	intake := "/api/v2/issues/" + rig.issue + "/search-intake"
	messageBody := map[string]string{"body": "Please review the result."}
	intakeBody := searchIntakeMessageInput{Body: "Please review the result.", Session: session}
	const composer = contracts.DispatchIssueComposerMessageSource
	if response := write(liveEntry, intake, "live-search-intake", intakeBody, composer); response.Code != http.StatusCreated {
		t.Fatalf("the same Search intake from the live build: got %d %s, want 201", response.Code, response.Body.String())
	}
	for _, row := range []struct {
		name     string
		response *httptest.ResponseRecorder
	}{
		{"unmarked", write(oldEntry, message, key, messageBody)},
		{"conflicting sources", write(oldEntry, message, key, messageBody, "issue-composer", "live-view")},
		{"search intake with composer source", write(oldEntry, intake, key, intakeBody, composer)},
	} {
		if row.response.Code != http.StatusGone || refusalCode(row.response.Body.Bytes()) != "BUILD_RETIRED" {
			t.Fatalf("%s: got %d %s, want 410 BUILD_RETIRED", row.name, row.response.Code, row.response.Body.String())
		}
	}
	if rows := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 0 {
		t.Fatalf("retired requests claimed %d keys, want 0", rows)
	}
	first := write(oldEntry, message, key, messageBody, composer)
	if first.Code != http.StatusCreated {
		t.Fatalf("marked issue message on the same retired page: got %d %s, want 201", first.Code, first.Body.String())
	}
	repeat := write(oldEntry, message, key, messageBody, composer)
	if repeat.Code != http.StatusCreated || !replayed(repeat) {
		t.Fatalf("marked issue message repeated under its original key: got %d %s, want a replayed 201", repeat.Code, repeat.Body.String())
	}
	created := decodeBody[model.Message](t, first)
	recovered := decodeBody[model.Message](t, repeat)
	if created.ID == "" || recovered.ID != created.ID || recovered.Body != created.Body {
		t.Fatalf("replayed message = %q %q, want %q %q", recovered.ID, recovered.Body, created.ID, created.Body)
	}
}
