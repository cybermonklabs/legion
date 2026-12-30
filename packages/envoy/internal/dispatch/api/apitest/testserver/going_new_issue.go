//go:build testhooks

package testserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

func (w CommandWitness) EndFrame(t *testing.T, path string) string {
	t.Helper()
	var frame string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(data::text, '')
		from going_run_events where run_id = $1::uuid and name = 'end' order by sequence desc limit 1`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&frame); err != nil {
		t.Fatal(err)
	}
	var tight bytes.Buffer
	if err := json.Compact(&tight, []byte(frame)); err != nil {
		t.Fatalf("the end of the run is no JSON: %s", frame)
	}
	return tight.String()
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

func (w CommandWitness) Ends(t *testing.T, path string) api.GoingRunWithPlanForTest {
	t.Helper()
	return testwait.Until(t, "the run to end", func() (api.GoingRunWithPlanForTest, bool) {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, res)
		return run, run.State == "done" || run.State == "failed" || run.State == "stopped"
	})
}

func (w CommandWitness) Requeue(t *testing.T, path string) {
	t.Helper()
	id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	apitest.SeedExec(t, w.Db, "give the run back to the queue", `update going_runs set state = 'queued', finished_at = null,
		lease_owner = null, lease_token = null, lease_ends_at = null where id = $1::uuid`, id)
	apitest.SeedExec(t, w.Db, "wake the planner", `select pg_notify('going_runs', $1)`, id)
}

func (w CommandWitness) FileByHand(t *testing.T, input api.GoingRunInputForTest) string {
	t.Helper()
	path := w.Ask(t, input)
	planner, claim := w.PlannerClaims(t, time.Minute)
	work := core.NewChangeWorkForTest(core.ChangeWorkFieldsForTest{A: planner, Run: claim})
	if state, err := core.ChangeWorkProposeFilingForTest(work, t.Context(), apitest.CommandWitnessAlice); state != "" || err != nil {
		t.Fatalf("propose the filing: state %q, %v", state, err)
	}
	if err := core.ChangeWorkCarryFilingForTest(work, t.Context(), apitest.CommandWitnessAlice); err != nil {
		t.Fatalf("create the filed issue: %v", err)
	}
	w.Requeue(t, path)
	return path
}

func (w CommandWitness) FailWrites(fails func(*http.Request) bool) {
	routes, intercept := (*api.ServerGoingWritesForTest(w.Server)), http.NewServeMux()
	intercept.HandleFunc("/", func(out http.ResponseWriter, req *http.Request) {
		if fails(req) {
			core.WriteJSON(out, http.StatusServiceUnavailable, core.ErrorBodyForTest{Code: apicode.InternalError.Name(), Error: "Dispatch is busy"})
			return
		}
		routes.ServeHTTP(out, req)
	})
	(*api.ServerGoingWritesForTest(w.Server)) = intercept
}

func (w CommandWitness) EndCount(t *testing.T, path string) int {
	t.Helper()
	var ends int
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events where run_id = $1::uuid and name = 'end'`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&ends); err != nil {
		t.Fatal(err)
	}
	return ends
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
