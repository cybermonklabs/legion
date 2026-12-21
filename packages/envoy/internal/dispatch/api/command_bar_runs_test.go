package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const commandBarRuns = "/api/v2/going-runs"

func startCommandBarRun(t *testing.T, handler http.Handler, login string) string {
	t.Helper()
	res := dispatchRequest(t, handler, http.MethodPost, commandBarRuns, map[string]string{"words": "What changed?"}, login)
	if res.Code != http.StatusCreated {
		t.Fatalf("create run: status=%d body=%s", res.Code, res.Body)
	}
	run := decodeBody[struct{ ID, State string }](t, res)
	if run.ID == "" || run.State != "queued" {
		t.Fatalf("created run = %+v, want id and queued state", run)
	}
	return run.ID
}

func TestCommandBarRunCreateReadResumeAndStop(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	run := startCommandBarRun(t, handler, "alice")
	path := commandBarRuns + "/" + run
	res := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if res.Code != http.StatusOK || decodeBody[struct{ Words string }](t, res).Words != "What changed?" {
		t.Fatalf("read run: status=%d body=%s", res.Code, res.Body)
	}
	if _, err := db.Pool.Exec(t.Context(), `insert into going_run_events (run_id, sequence, name, data) values ($1, 1, 'text', '{"text":"first"}'), ($1, 2, 'text', '{"text":"second"}')`, run); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		res = dispatchRequest(t, handler, http.MethodPost, path+"/stop", nil, "alice")
		if res.Code != http.StatusOK || decodeBody[struct{ State string }](t, res).State != "stopped" {
			t.Fatalf("stop run: status=%d body=%s", res.Code, res.Body)
		}
	}
	request := newDispatchRequest(t, http.MethodGet, path+"/events", nil, "alice")
	request.Header.Set("Last-Event-ID", "1")
	res = httptest.NewRecorder()
	handler.ServeHTTP(res, request)
	body := res.Body.String()
	if res.Code != http.StatusOK || strings.Contains(body, "id: 1\n") || !strings.Contains(body, "id: 2\nevent: text\n") || !strings.Contains(body, "id: 3\nevent: end\n") || strings.Count(body, "event: end\n") != 1 {
		t.Fatalf("resume run: status=%d body=%s", res.Code, body)
	}
}

func TestCommandBarRunOwnerAndInputRefusals(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	run := startCommandBarRun(t, handler, "alice")
	path := commandBarRuns + "/" + run
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, path}, {http.MethodGet, path + "/events"}, {http.MethodPost, path + "/stop"},
	} {
		res := dispatchRequest(t, handler, route.method, route.path, nil, "bob")
		if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), `"GOING_RUN_NOT_FOUND"`) {
			t.Errorf("%s %s: status=%d body=%s", route.method, route.path, res.Code, res.Body)
		}
	}
	res := dispatchRequest(t, handler, http.MethodPost, commandBarRuns, map[string]string{"words": "Read this", "mode": "unknown"}, "alice")
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"RUN_MODE_UNKNOWN"`) {
		t.Errorf("unknown mode: status=%d body=%s", res.Code, res.Body)
	}
	req := httptest.NewRequest(http.MethodPost, commandBarRuns, strings.NewReader(`{"words":"Read this"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer agent-token")
	res = httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden || !strings.Contains(res.Body.String(), `"RUN_NEEDS_PERSON_CREDENTIAL"`) {
		t.Errorf("shared token: status=%d body=%s", res.Code, res.Body)
	}
}

func TestCommandBarRunMaintenanceKeepsYoungRun(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	kept := startCommandBarRun(t, handler, "alice")
	old := startCommandBarRun(t, handler, "alice")
	if _, err := db.Pool.Exec(t.Context(), `update going_runs set created_at = now() - interval '8 days' where id = $1`, old); err != nil {
		t.Fatal(err)
	}
	maintenancePass(t.Context(), db.Pool, nil)
	for _, tc := range []struct{ id string; count int }{{kept, 1}, {old, 0}} {
		var count int
		if err := db.Pool.QueryRow(t.Context(), `select count(*) from going_runs where id = $1`, tc.id).Scan(&count); err != nil || count != tc.count {
			t.Error(fmt.Errorf("retained run %s: count=%d, want %d: %v", tc.id, count, tc.count, err))
		}
	}
}
