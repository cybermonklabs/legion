//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func (w CommandWitness) ApproveEveryRow(t *testing.T, as http.Handler, path string, plan goingplan.Plan) *httptest.ResponseRecorder {
	t.Helper()
	tick := true
	input := apiMoveGoing.GoingReviewInputForTest{Decision: "approve", Plan: plan.Number, Version: plan.Version}
	for _, row := range plan.Rows {
		input.Rows = append(input.Rows, goingplan.Tick{Row: row.Number, Tick: &tick})
	}
	return apitest.DispatchRequest(t, as, http.MethodPut, path+"/plan-review", input, "")
}

func (w CommandWitness) HoldWrites(t *testing.T, path string) *lockstep.Hold {
	t.Helper()
	return lockstep.HoldRow(t, w.Db, &lockstep.Hold{Name: "the run's writes"},
		`select pg_advisory_xact_lock(hashtextextended('going_plan_writes:' || $1, 0))`, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
}

func (w CommandWitness) PlanFromVault(t *testing.T, words string, decisions *apitest.ScriptedDecisions) (string, goingplan.Plan) {
	t.Helper()
	CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	path, plan, _ := w.PlanAfter(t, "what is VAULT-1 about", words, decisions)
	return path, plan
}

func (w CommandWitness) PlanAfter(t *testing.T, question, words string, decisions *apitest.ScriptedDecisions) (string, goingplan.Plan, string) {
	t.Helper()
	c := w.Converse(t, w.Bob)
	given := c.Ask(t, question, apitest.HarbourAnswer, &apitest.ScriptedDecisions{})
	c.Script.Store(decisions)
	c.Writer.Say(`{"issues":[{"title":"Change the lock of the gate"}]}`)
	res := apitest.DispatchRequest(t, w.Bob, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "do", Continues: c.Last}, "")
	apitest.RequireCommandStatus(t, "start a change run", res, http.StatusCreated)
	path := apitest.CommandBarRuns + "/" + apitest.DecodeBody[struct{ ID string }](t, res).ID
	testwait.Until(t, "the plan to wait for its person", func() (string, bool) {
		read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", read, http.StatusOK)
		state := apitest.DecodeBody[struct{ State string }](t, read).State
		return state, state == "waiting"
	})
	read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, "")
	apitest.RequireCommandStatus(t, "read the plan", read, http.StatusOK)
	return path, apitest.DecodeBody[goingplan.Plan](t, read), given
}
