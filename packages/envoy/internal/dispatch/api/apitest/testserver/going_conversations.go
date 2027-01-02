//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
)

func (w CommandWitness) ParkProposal(t *testing.T, words string, changes ...agentwire.PlanChange) (string, agentwire.Client) {
	t.Helper()
	return w.ParkProposalOf(t, apiMoveGoing.GoingRunInputForTest{Words: words,
		Context: &apiMoveGoing.GoingContextInputForTest{Path: "/issues/" + apitest.CommandWitnessProject + "-1", Project: apitest.CommandWitnessProject}}, changes...)
}

func (w CommandWitness) ParkProposalOf(t *testing.T, input apiMoveGoing.GoingRunInputForTest, changes ...agentwire.PlanChange) (string, agentwire.Client) {
	t.Helper()
	words := input.Words
	created := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, input, "")
	apitest.RequireCommandStatus(t, "start command run", created, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, created).ID
	client, request := E4Lease(t, w.Server, id)
	request.Proposal = &agentwire.PlanProposal{Summary: words, Changes: changes}
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("store the proposal: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	if err := client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: request.LeaseToken, State: agentwire.StateWaiting}); err != nil {
		t.Fatalf("park the run for review: %v", err)
	}
	return id, client
}

func ListGoingConversations(t *testing.T, handler http.Handler, query string) core.PageForTest[apiMoveGoing.GoingConversationForTest] {
	t.Helper()
	res := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.GoingConversations+query, nil, "")
	apitest.RequireCommandStatus(t, "GET "+apitest.GoingConversations, res, http.StatusOK)
	return apitest.DecodeBody[core.PageForTest[apiMoveGoing.GoingConversationForTest]](t, res)
}

func ReadGoingConversation(t *testing.T, handler http.Handler, id string) apiMoveGoing.GoingConversationReadForTest {
	t.Helper()
	res := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.GoingConversations+"/"+id, nil, "")
	apitest.RequireCommandStatus(t, "GET "+apitest.GoingConversations+"/{id}", res, http.StatusOK)
	return apitest.DecodeBody[apiMoveGoing.GoingConversationReadForTest](t, res)
}
