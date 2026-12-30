//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it holds GET /api/v1/projects under the hook's 1 s delay, a wall-clock bound the load of tests running beside it could use up.
func TestTheRouteDelayHookDelaysOnlyItsRoute(t *testing.T) {
	const delay = time.Second
	handler, registry := observedRouter(t, map[string]string{
		"DISPATCH_TEST_ROUTE_DELAY": "GET /api/v1/whoami=" + delay.String(),
	}, storetest.Open(t))
	if response := agentGet(handler, "/api/v1/whoami"); response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/whoami: %d %s", response.Code, response.Body.String())
	}
	if response := agentGet(handler, "/api/v1/projects"); response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/projects: %d %s", response.Code, response.Body.String())
	}
	text := string(registry.Text(accesslog.RequestDurationMetric))
	if took := seriesCount(t, text, accesslog.RequestDurationMetric+`_sum{method="GET",route="/api/v1/whoami",code="2xx"}`); took < delay.Seconds() {
		t.Errorf("the delayed route was observed at %g s, want at least its %s delay", took, delay)
	}
	if took := seriesCount(t, text, accesslog.RequestDurationMetric+`_sum{method="GET",route="/api/v1/projects",code="2xx"}`); took >= delay.Seconds() {
		t.Errorf("the route the hook does not name was observed at %g s, as delayed as the hooked one", took)
	}
}

func TestTheRouteDelayHookRefusesAValueItCannotRead(t *testing.T) {
	t.Parallel()
	for value, naming := range map[string]string{
		"GET /api/v1/whoami=0s": "not a positive Go duration",
		"GET /api/v1/whoami":    "is not <METHOD> <pattern>=<value>",
	} {
		refusedWith(t, map[string]string{"DISPATCH_TEST_ROUTE_DELAY": value}, naming)
	}
	if hooks := resolveWith(t, nil).TestRouteHooks; hooks.DelayRoute != "" || hooks.Delay != 0 {
		t.Errorf("unset, the delay hook reads %+v, want none", hooks)
	}
}

func TestThePlantHookAddsTheItemToOnlyItsRoute(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('TT-1', 'TT', 1, 'Read', '{"kind":"user","id":"alice"}', 'U'),
			('TT-2', 'TT', 2, 'Planted', '{"kind":"user","id":"alice"}', 'V')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	handler, _ := observedRouter(t, map[string]string{
		"DISPATCH_TEST_PLANT_ITEM": "GET /api/v1/projects=TT-2",
	}, database)
	hooked := agentGet(handler, "/api/v1/projects")
	if hooked.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/projects: %d %s", hooked.Code, hooked.Body.String())
	}
	var planted struct {
		Key   string `json:"key"`
		Title string `json:"title"`
	}
	var answer any
	if err := json.Unmarshal(hooked.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode GET /api/v1/projects: %v", err)
	}
	var item any
	switch answer := answer.(type) {
	case []any:
		if len(answer) == 0 {
			t.Fatalf("GET /api/v1/projects answered an empty array: %s", hooked.Body.String())
		}
		item = answer[len(answer)-1]
	case map[string]any:
		item = answer["planted"]
	}
	encoded, _ := json.Marshal(item)
	if err := json.Unmarshal(encoded, &planted); err != nil || planted.Key != "TT-2" || planted.Title != "Planted" {
		t.Fatalf("GET /api/v1/projects answered %s, want TT-2's read planted in it", hooked.Body.String())
	}
	other := agentGet(handler, "/api/v1/issues/TT-1")
	if other.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/TT-1: %d %s", other.Code, other.Body.String())
	}
	var read map[string]json.RawMessage
	if err := json.Unmarshal(other.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode GET /api/v1/issues/TT-1: %v", err)
	}
	if _, found := read["planted"]; found || strings.Contains(other.Body.String(), `"TT-2"`) {
		t.Fatalf("a route the hook does not name answered a planted item: %s", other.Body.String())
	}
}

func TestThePlantHookRefusesAValueItCannotRead(t *testing.T) {
	t.Parallel()
	for value, naming := range map[string]string{
		"GET /api/v1/projects=tt": "not an issue key",
		"GET /api/v1/projects=":   "is not <METHOD> <pattern>=<value>",
	} {
		refusedWith(t, map[string]string{"DISPATCH_TEST_PLANT_ITEM": value}, naming)
	}
	if hooks := resolveWith(t, nil).TestRouteHooks; hooks.PlantRoute != "" || hooks.PlantIssue != "" {
		t.Errorf("unset, the plant hook reads %+v, want none", hooks)
	}
}

func TestARouteHookOnAnUnmountedRouteStopsTheRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ setting, value, route string }{
		{"DISPATCH_TEST_ROUTE_DELAY", "GET /api/v1/nothing=1s", "GET /api/v1/nothing"},
		{"DISPATCH_TEST_ROUTE_DELAY", "GET /ws/live=1s", "GET /ws/live"},
		{"DISPATCH_TEST_PLANT_ITEM", "GET /api/v1/nothing=TT-2", "GET /api/v1/nothing"},
		{"DISPATCH_TEST_PLANT_ITEM", "GET /auth/whoami=TT-2", "GET /auth/whoami"},
	} {
		t.Run(row.setting+" "+row.value, func(t *testing.T) {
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
