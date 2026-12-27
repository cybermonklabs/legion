package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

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

type answeredEntryFloor struct {
	Entry      string      `json:"entry"`
	Serving    bool        `json:"serving"`
	BuildFloor json.Number `json:"build_floor"`
}

func TestDashboardBuildsV2AnswersTheLowestStoredBuildFloorOfEachLiveEntry(t *testing.T) {
	t.Parallel()
	const above, below, shared = "/assets/index-above.js", "/assets/index-below.js", "/assets/index-shared.js"
	handler, database, _ := newTestServer(t, testServerOptions{dashboardEntry: shared})
	publishBuild(t, database, "below", below)
	for _, build := range []struct {
		build, entry string
		floor        int
	}{
		{"above", above, 7},
		{"shared-higher", shared, 5},
		{"shared-lower", shared, 3},
		{"shared-gone", shared, 1},
	} {
		publishBuild(t, database, build.build, build.entry)
		if _, err := database.Pool.Exec(t.Context(), `update dashboard_builds set build_floor = $2 where build = $1`, build.build, build.floor); err != nil {
			t.Fatalf("store build floor %d for build %s: %v", build.floor, build.build, err)
		}
	}
	for _, build := range []string{"below", "above", "shared-higher", "shared-lower", "shared-lower"} {
		registerProcess(t, database, build, -pastTheRun.Seconds())
	}
	registerProcess(t, database, "shared-gone", processes.LiveWindow.Seconds()+60)

	requireAnswer := func(query string, limit, offset int, want ...answeredEntryFloor) {
		t.Helper()
		target := "/api/v2/dashboard-builds" + query
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
		body := decodeBody[page[answeredEntryFloor]](t, response)
		if !slices.Equal(body.Items, want) || body.Total != 3 || body.Limit != limit || body.Offset != offset {
			t.Errorf("GET %s: %+v, want items %+v, total 3, limit %d, offset %d", target, body, want, limit, offset)
		}
		for _, item := range decodeBody[page[map[string]json.RawMessage]](t, response).Items {
			if len(item) != 3 {
				t.Errorf("GET %s exposed %v, want only entry, serving and build_floor", target, item)
			}
		}
	}
	requireAnswer("", defaultListLimit, 0,
		answeredEntryFloor{above, false, "7"}, answeredEntryFloor{below, false, "0"}, answeredEntryFloor{shared, true, "3"})
	requireAnswer("?limit=1&offset=2", 1, 2, answeredEntryFloor{shared, true, "3"})

	if _, err := database.Pool.Exec(t.Context(), `
		update server_processes set heartbeat_at = now() - make_interval(secs => $1) where dashboard_build = 'shared-lower'`,
		processes.LiveWindow.Seconds()+60); err != nil {
		t.Fatalf("age the processes of the lower build: %v", err)
	}
	requireAnswer("?limit=1&offset=2", 1, 2, answeredEntryFloor{shared, true, "5"})

	if code, body, _ := getDashboardBuildsAs(t, handler, "cookie"); code != http.StatusOK || body.Serving != shared || !slices.Equal(body.Live, []string{above, below, shared}) {
		t.Errorf("GET /api/v1/dashboard/builds: %d %+v, want serving %s and the three live entries", code, body, shared)
	}
}
