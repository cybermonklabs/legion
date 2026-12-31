//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
)

// ProposeByToken proposes a rename in a run that a personal token started, so the run's credential is
// that token and only the check of the reviewer's own sign-in reads a session.
func (w CommandWitness) ProposeByToken(t *testing.T) (string, goingplan.Plan, agentwire.Client) {
	t.Helper()
	issue := CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry timetable")
	token := apitest.MintPersonalToken(t, w.Alice, "", "command starter", nil)
	input := going.GoingRunInputForTest{Words: "Rename the ferry timetable"}
	created := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, input, token.Token)
	apitest.RequireCommandStatus(t, "start a run with the personal token", created, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, created).ID
	client, proposal := E4Lease(t, w.Server, id)
	proposal.Proposal = &agentwire.PlanProposal{Summary: input.Words, Changes: []agentwire.PlanChange{apitest.E4Rename(t, issue, "Approved ferry timetable")}}
	if answer, err := client.Call(t.Context(), proposal); err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("propose the rename: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	path := apitest.CommandBarRuns + "/" + id
	return path, w.ReadPlan(t, path), client
}

func (w CommandWitness) ApproveUnderKey(t *testing.T, path string, plan goingplan.Plan, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := apitest.NewDispatchRequest(t, http.MethodPut, path+"/plan-review", map[string]any{
		"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []apitest.CommandTick{{Row: 0, Tick: true}},
	}, "")
	req.Header.Set(contracts.IdempotencyKeyHeader, key)
	res := httptest.NewRecorder()
	w.Alice.ServeHTTP(res, req)
	return res
}
