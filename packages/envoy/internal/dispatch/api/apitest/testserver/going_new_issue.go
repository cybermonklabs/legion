//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (w CommandWitness) Filed(t *testing.T, title string) apitest.CommandIssue {
	t.Helper()
	for _, issue := range w.Issues(t) {
		if issue.Title == title {
			return issue
		}
	}
	t.Fatalf("no issue titled %q was filed: %+v", title, w.Issues(t))
	return apitest.CommandIssue{}
}

func (w CommandWitness) Notes(t *testing.T, path string) string {
	t.Helper()
	var notes string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(data->>'label', ' | ' order by sequence), '')
		from going_run_events where run_id = $1::uuid and name = 'call'`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	return notes
}

func (w CommandWitness) StoredNotes(t *testing.T, path string) string {
	t.Helper()
	var notes string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(note, ' | ' order by step), '')
		from going_run_steps where run_id = $1::uuid`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	return notes
}

func (w CommandWitness) SpecOf(t *testing.T, key string) string {
	t.Helper()
	read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v1/issues/"+key+"/artifacts/spec/text", nil, "")
	if read.Code == http.StatusNotFound {
		return ""
	}
	if read.Code != http.StatusOK {
		t.Fatalf("read the spec of %s: status=%d body=%s", key, read.Code, read.Body.String())
	}
	return apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, read).Markdown
}

func (w CommandWitness) LabelsOf(t *testing.T, key string) []string {
	t.Helper()
	var labels []string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(labels, '{}') from issues where key = $1`, key).Scan(&labels); err != nil {
		t.Fatal(err)
	}
	return labels
}

func (w CommandWitness) RouteOf(t *testing.T, key string) string {
	t.Helper()
	var route string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(route, '') from issues where key = $1`, key).Scan(&route); err != nil {
		t.Fatal(err)
	}
	return route
}

func (w CommandWitness) Ends(t *testing.T, path string) apiMoveGoing.GoingRunWithPlanForTest {
	t.Helper()
	return testwait.Until(t, "the run to end", func() (apiMoveGoing.GoingRunWithPlanForTest, bool) {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		run := apitest.DecodeBody[apiMoveGoing.GoingRunWithPlanForTest](t, res)
		return run, run.State == "done" || run.State == "failed" || run.State == "stopped"
	})
}

func (w CommandWitness) StoredEnd(t *testing.T, path string) (state, reason string) {
	t.Helper()
	ended := testwait.Until(t, "the stored run to end", func() ([2]string, bool) {
		var stored [2]string
		if err := w.Db.Pool.QueryRow(t.Context(), `select state, coalesce(stop_reason, '') from going_runs where id = $1::uuid`, apitest.RunIDOf(path)).
			Scan(&stored[0], &stored[1]); err != nil {
			t.Fatalf("read the stored run %s: %v", path, err)
		}
		return stored, stored[0] == "done" || stored[0] == "failed" || stored[0] == "stopped"
	})
	return ended[0], ended[1]
}

func (w CommandWitness) StoredRowStates(t *testing.T, path string) []string {
	t.Helper()
	var states []string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(state order by row), '{}') from going_plan_rows
		where run_id = $1::uuid and plan = (select max(plan) from going_plans where run_id = $1::uuid)`, apitest.RunIDOf(path)).Scan(&states); err != nil {
		t.Fatalf("read the stored rows of %s: %v", path, err)
	}
	return states
}

func (w CommandWitness) FailWrites(fails func(*http.Request) bool) {
	routes, intercept := GoingWritesOf(w.Server).Handler(), http.NewServeMux()
	intercept.HandleFunc("/", func(out http.ResponseWriter, req *http.Request) {
		if fails(req) {
			core.WriteJSON(out, http.StatusServiceUnavailable, core.ErrorBodyForTest{Code: apicode.InternalError.Name(), Error: "Dispatch is busy"})
			return
		}
		routes.ServeHTTP(out, req)
	})
	GoingWritesOf(w.Server).Put(intercept)
}

// LoseAnswers carries out each write that lost matches and then answers it with 503, as a server
// that stopped right after the write committed would.
func (w CommandWitness) LoseAnswers(lost func(*http.Request) bool) {
	routes, intercept := GoingWritesOf(w.Server).Handler(), http.NewServeMux()
	intercept.HandleFunc("/", func(out http.ResponseWriter, req *http.Request) {
		if lost(req) {
			routes.ServeHTTP(httptest.NewRecorder(), req)
			core.WriteJSON(out, http.StatusServiceUnavailable, core.ErrorBodyForTest{Code: apicode.InternalError.Name(), Error: "Dispatch stopped"})
			return
		}
		routes.ServeHTTP(out, req)
	})
	GoingWritesOf(w.Server).Put(intercept)
}

func (w CommandWitness) VaultBlock(t *testing.T, spec string) (string, func(func(string, ...any))) {
	t.Helper()
	CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
	vault := apitest.CreateSpecIssue(t, w.Alice, "VAULT", spec)
	ids := BlockIDsByText(t, w.Alice, vault.PrimaryArtifactID)
	if len(ids) != 1 {
		t.Fatalf("the spec of %s holds the blocks %v, want one", vault.Key, ids)
	}
	var block string
	for _, id := range ids {
		block = "dispatch://" + vault.Key + "/spec#b-" + text.EncodeBlockID(id)
	}
	revoke := func(fail func(string, ...any)) {
		if _, err := w.Db.Pool.Exec(context.Background(), `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessBob); err != nil {
			fail("make VAULT bob's private project: %v", err)
		}
		if read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+vault.Key, nil, ""); read.Code != http.StatusNotFound {
			fail("control: alice reads %s after VAULT became private: status %d", vault.Key, read.Code)
		}
	}
	return block, revoke
}
