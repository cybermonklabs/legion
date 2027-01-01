//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (w CommandWitness) Ask(t *testing.T, input going.GoingRunInputForTest) string {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, input, "")
	apitest.RequireCommandStatus(t, "start a command-bar run", res, http.StatusCreated)
	return apitest.CommandBarRuns + "/" + apitest.DecodeBody[struct{ ID string }](t, res).ID
}

func (w CommandWitness) Reaches(t *testing.T, path, state string) going.GoingRunWithPlanForTest {
	t.Helper()
	return testwait.Until(t, "the run to be "+state, func() (going.GoingRunWithPlanForTest, bool) {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		run := apitest.DecodeBody[going.GoingRunWithPlanForTest](t, res)
		if run.State == "failed" && state != "failed" {
			t.Fatalf("the run failed: %s", res.Body)
		}
		return run, run.State == state
	})
}

func (w CommandWitness) Replies(t *testing.T, path string) string {
	t.Helper()
	var words string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(data->>'text', ' ' order by sequence), '')
		from going_run_events where run_id = $1::uuid and name = 'reply'`, strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&words); err != nil {
		t.Fatal(err)
	}
	return words
}

func (w CommandWitness) Approve(t *testing.T, path string) {
	t.Helper()
	plan := w.Reaches(t, path, "waiting").Plan
	var ticks []apitest.CommandTick
	for _, row := range plan.Rows {
		ticks = append(ticks, apitest.CommandTick{Row: row.Number, Tick: true})
	}
	apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, *plan, ticks...), http.StatusOK)
}

func (w CommandWitness) RequireRowsDone(t *testing.T, run going.GoingRunWithPlanForTest, count int) {
	t.Helper()
	if len(run.Plan.Rows) != count {
		t.Fatalf("plan = %+v, want %d rows", run.Plan, count)
	}
	for _, row := range run.Plan.Rows {
		if row.State != "done" || row.Reason != "" {
			t.Fatalf("change %d is %s: %s", row.Number+1, row.State, row.Reason)
		}
	}
}
