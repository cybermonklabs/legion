//go:build testhooks

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_ROUTE_DELAY": func(t *testing.T) {
		const name = "DISPATCH_TEST_ROUTE_DELAY"
		if hooks := resolveWith(t, nil).RouteHooks; hooks != (core.TestRouteHooks{}) {
			t.Errorf("%s unset: the route hooks are %+v, want none", name, hooks)
		}
		want := core.TestRouteHooks{DelayRoute: "GET /api/v1/issues/{key}/events", Delay: 1500 * time.Millisecond}
		if hooks := resolveWith(t, map[string]string{name: "GET /api/v1/issues/{key}/events=1500ms"}).RouteHooks; hooks != want {
			t.Errorf("the route hooks are %+v, want %+v", hooks, want)
		}
		refusedWith(t, map[string]string{name: "GET /api/v1/whoami=0s"}, "not a positive Go duration")
		refusedWith(t, map[string]string{name: "GET /api/v1/whoami"}, "is not <METHOD> <pattern>=<value>")
	},
	"DISPATCH_TEST_PLANT_ITEM": func(t *testing.T) {
		const name = "DISPATCH_TEST_PLANT_ITEM"
		want := core.TestRouteHooks{PlantRoute: "GET /api/v1/issues/{key}/references", PlantIssue: "PROBEB-1"}
		if hooks := resolveWith(t, map[string]string{name: "GET /api/v1/issues/{key}/references=PROBEB-1"}).RouteHooks; hooks != want {
			t.Errorf("the route hooks are %+v, want %+v", hooks, want)
		}
		refusedWith(t, map[string]string{name: "GET /api/v1/projects=tt"}, "not an issue key")
		refusedWith(t, map[string]string{name: "GET /api/v1/projects="}, "is not <METHOD> <pattern>=<value>")
	},
})

func agentGet(handler http.Handler, target string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func secondsObserved(t *testing.T, registry *metrics.Registry, route string) float64 {
	t.Helper()
	sample := accesslog.RequestDurationMetric + `_sum{method="GET",route="` + route + `",code="2xx"} `
	text := string(registry.Text(accesslog.RequestDurationMetric))
	for line := range strings.SplitSeq(text, "\n") {
		if value, found := strings.CutPrefix(line, sample); found {
			seconds, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the line %q: %v", line, err)
			}
			return seconds
		}
	}
	t.Fatalf("no line %s in\n%s", sample, text)
	return 0
}

//nolint:paralleltest // it holds the route the hook does not name under the hook's 1 s delay, a wall-clock bound the load of tests running beside it could use up.
func TestTheRouteDelayHookDelaysOnlyItsRoute(t *testing.T) {
	const delay = time.Second
	registry := metrics.New()
	observer := accesslog.NewObserver(registry, routes.TimedRoutes())
	router := routerFor(t, resolveWith(t, map[string]string{"DISPATCH_TEST_ROUTE_DELAY": "GET /api/v1/whoami=" + delay.String()}),
		routes.AppContextOptions{Store: storetest.Open(t)})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		router.ServeHTTP(w, r.WithContext(accesslog.WithObserver(r.Context(), observer)))
	})
	for _, target := range []string{"/api/v1/whoami", "/api/v1/projects"} {
		if response := agentGet(handler, target); response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
	}
	if took := secondsObserved(t, registry, "/api/v1/whoami"); took < delay.Seconds() {
		t.Errorf("the delayed route was observed at %g s, want at least its %s delay", took, delay)
	}
	if took := secondsObserved(t, registry, "/api/v1/projects"); took >= delay.Seconds() {
		t.Errorf("the route the hook does not name was observed at %g s, as slow as the delayed one", took)
	}
}

func TestThePlantHookAddsAnIssueItsCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, owner, visibility) values
			('PUB', 'Public', 'olga@example.com', 'olga@example.com', 'public'),
			('PRIV', 'Private', 'olga@example.com', 'olga@example.com', 'private');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'Read', '{"kind":"user","id":"olga@example.com"}', 'U'),
			('PRIV-1', 'PRIV', 1, 'Planted', '{"kind":"user","id":"olga@example.com"}', 'U');
	`); err != nil {
		t.Fatalf("seed a public and a private project: %v", err)
	}
	handler := routerFor(t, resolveWith(t, map[string]string{"DISPATCH_TEST_PLANT_ITEM": "GET /api/v1/issues/{key}/references=PRIV-1"}),
		routes.AppContextOptions{Store: database})
	if hidden := agentGet(handler, "/api/v1/issues/PRIV-1"); hidden.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/issues/PRIV-1: %d, want 404: a caller that sees the issue shows nothing of the plant", hidden.Code)
	}
	hooked := agentGet(handler, "/api/v1/issues/PUB-1/references")
	if hooked.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/PUB-1/references: %d %s", hooked.Code, hooked.Body.String())
	}
	var answer struct {
		Planted struct {
			Key   string `json:"key"`
			Title string `json:"title"`
		} `json:"planted"`
	}
	if err := json.Unmarshal(hooked.Body.Bytes(), &answer); err != nil || answer.Planted.Key != "PRIV-1" || answer.Planted.Title != "Planted" {
		t.Fatalf("GET /api/v1/issues/PUB-1/references answered %s (%v), want PRIV-1 planted in it", hooked.Body.String(), err)
	}
	if other := agentGet(handler, "/api/v1/issues/PUB-1"); other.Code != http.StatusOK || strings.Contains(other.Body.String(), "PRIV-1") {
		t.Fatalf("GET /api/v1/issues/PUB-1, which the hook does not name: %d %s", other.Code, other.Body.String())
	}
}

func TestARouteHookOnAnUnmountedRouteStopsTheRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ setting, value, route string }{
		{"DISPATCH_TEST_ROUTE_DELAY", "GET /api/v1/nothing=1s", "GET /api/v1/nothing"},
		{"DISPATCH_TEST_PLANT_ITEM", "GET /auth/whoami=TT-2", "GET /auth/whoami"},
	} {
		t.Run(row.setting, func(t *testing.T) {
			t.Parallel()
			boot := resolveWith(t, map[string]string{row.setting: row.value})
			refusal := func() (refusal any) {
				defer func() { refusal = recover() }()
				routerFor(t, boot, routes.AppContextOptions{})
				return nil
			}()
			text, _ := refusal.(string)
			if want := row.setting + ": the route table mounts no " + row.route; !strings.Contains(text, want) {
				t.Fatalf("registering the routes under %s=%q refused with %v, want a refusal naming %q", row.setting, row.value, refusal, want)
			}
		})
	}
}
