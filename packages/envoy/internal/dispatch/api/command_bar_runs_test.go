package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

func TestIssueReferencesKeepTheCommandBarRunsAuthorCredential(t *testing.T) {
	t.Parallel()
	handler, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "BAR", "References to a Command Bar run")
	public := "dispatch://" + createTestIssue(t, handler, "PUB", "An issue anyone can read")
	run := "dispatch://interaction/" + startCommandBarRun(t, handler, "alice")
	createReferenceAPIComment(t, handler, issue, "The run: "+run+". A public issue: "+public+".")

	bears := func(links []model.ReferenceLink, address string) bool {
		return slices.ContainsFunc(links, func(link model.ReferenceLink) bool { return link.Node.Ref == address })
	}
	actor, _, err := served.optionalActor(newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/references", nil, "alice"))
	if err != nil || actor.Credential == nil || !actor.Credential.Holds(model.ScopePerson) {
		t.Fatalf("resolve alice's person-scoped credential: %v", err)
	}
	// Both reads use the same author and issue. Only the live credential can prove the scope
	// needed to read the run; the actor saved on a record cannot.
	for _, reader := range []struct {
		name string
		who  model.Actor
		want bool
	}{
		{"live actor", actor, true},
		{"Recorded()", actor.Recorded(), false},
	} {
		closure, err := refs.Closure(t.Context(), db.Pool, reader.who, issue, testOrigins)
		if err != nil || !bears(closure.Links, public) || bears(closure.Links, run) != reader.want {
			t.Fatalf("%s: issue links %+v (%v), want the public issue and run present=%t", reader.name, closure.Links, err, reader.want)
		}
	}

	for _, route := range []string{
		"/api/v1/issues/" + issue + "/references",
		"/api/v2/issues/" + issue + "/references?relation=links",
	} {
		for _, login := range []string{"alice", "bob"} {
			response := dispatchRequest(t, handler, http.MethodGet, route, nil, login)
			requireTaken(t, login+" reads "+route, response, http.StatusOK)
			answer := decodeBody[struct {
				Links []model.ReferenceLink `json:"links"`
				Items []model.ReferenceLink `json:"items"`
			}](t, response)
			links := append(answer.Links, answer.Items...)
			if want := login == "alice"; !bears(links, public) || bears(links, run) != want || !want && strings.Contains(response.Body.String(), run) {
				t.Errorf("%s reads %s: %s, want the public issue and run present=%t", login, route, response.Body, want)
			}
		}
	}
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
	lease, err := goingrun.Claim(t.Context(), db.Pool, "worker", 1)
	if err != nil || lease == nil || lease.ID != run {
		t.Fatalf("claim run: %+v, %v", lease, err)
	}
	if sequence, err := goingrun.Append(t.Context(), db.Pool, run, lease.LeaseToken, []goingrun.Frame{
		{Name: "text", Data: []byte(`{"text":"first"}`)},
		{Name: "text", Data: []byte(`{"text":"second"}`)},
	}); err != nil || sequence != 2 {
		t.Fatalf("write with live lease: sequence=%d, %v", sequence, err)
	}
	for range 2 {
		res = dispatchRequest(t, handler, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, "alice")
		if res.Code != http.StatusOK || decodeBody[struct{ State string }](t, res).State != "stopped" {
			t.Fatalf("stop run: status=%d body=%s", res.Code, res.Body)
		}
	}
	if _, err := goingrun.Append(t.Context(), db.Pool, run, lease.LeaseToken, []goingrun.Frame{
		{Name: "text", Data: []byte(`{"text":"write after stop"}`)},
	}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("write with stopped run's lease: %v, want no rows", err)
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
	for _, route := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, path, nil},
		{http.MethodGet, path + "/events", nil},
		{http.MethodPut, path + "/state", map[string]string{"state": "stopped"}},
	} {
		res := dispatchRequest(t, handler, route.method, route.path, route.body, "bob")
		if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), `"GOING_RUN_NOT_FOUND"`) {
			t.Errorf("%s %s: status=%d body=%s", route.method, route.path, res.Code, res.Body)
		}
	}
	res := dispatchRequest(t, handler, http.MethodPut, path+"/state", map[string]string{"state": "running"}, "alice")
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"STATE_INVALID"`) {
		t.Errorf("unknown state: status=%d body=%s", res.Code, res.Body)
	}
	res = dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if res.Code != http.StatusOK || decodeBody[struct{ State string }](t, res).State != "queued" {
		t.Fatalf("foreign and invalid state writes must leave the run queued: status=%d body=%s", res.Code, res.Body)
	}
	res = dispatchRequest(t, handler, http.MethodPost, commandBarRuns, map[string]string{"words": "Read this", "mode": "unknown"}, "alice")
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
	for _, tc := range []struct {
		id    string
		count int
	}{{kept, 1}, {old, 0}} {
		var count int
		if err := db.Pool.QueryRow(t.Context(), `select count(*) from going_runs where id = $1`, tc.id).Scan(&count); err != nil || count != tc.count {
			t.Errorf("retained run %s: count=%d, want %d: %v", tc.id, count, tc.count, err)
		}
	}
	var state string
	if err := db.Pool.QueryRow(t.Context(), `
		select state from graph_nodes where kind = 'interaction' and id = $1
	`, old).Scan(&state); err != nil || state != "gone" {
		t.Errorf("expired run's interaction state = %q, want gone: %v", state, err)
	}
}
