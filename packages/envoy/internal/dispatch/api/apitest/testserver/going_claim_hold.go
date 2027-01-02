//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func (w CommandWitness) ProposeAs(t *testing.T, person http.Handler, client agentwire.Client, words string, change agentwire.PlanChange) string {
	t.Helper()
	started := apitest.DispatchRequest(t, person, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words}, "")
	apitest.RequireCommandStatus(t, "start "+words, started, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, started).ID
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "proposer"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("lease %s = %+v, %v", words, claim.Run, err)
	}
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Step: 1, Call: 1,
		Kind: agentwire.KindPlan, Proposal: &agentwire.PlanProposal{Summary: words, Changes: []agentwire.PlanChange{change}}})
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("propose %s: HTTP %d %s, %v", words, answer.Status, answer.Body, err)
	}
	return apitest.CommandBarRuns + "/" + id
}

func (w CommandWitness) ApproveAs(t *testing.T, person http.Handler, path string) {
	t.Helper()
	read := apitest.DispatchRequest(t, person, http.MethodGet, path+"/plan", nil, "")
	apitest.RequireCommandStatus(t, "read the plan of "+path, read, http.StatusOK)
	plan := apitest.DecodeBody[goingplan.Plan](t, read)
	approved := apitest.DispatchRequest(t, person, http.MethodPut, path+"/plan-review", struct {
		Decision string                `json:"decision"`
		Plan     int                   `json:"plan"`
		Version  string                `json:"version"`
		Rows     []apitest.CommandTick `json:"rows"`
	}{"approve", plan.Number, plan.Version, []apitest.CommandTick{{Row: 0, Tick: true}}}, "")
	apitest.RequireCommandStatus(t, "approve "+path, approved, http.StatusOK)
}
