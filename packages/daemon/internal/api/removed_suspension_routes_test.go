package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// No agent is suspended, resumed or made to forget its session on its own any more: the
// controller's `agents/suspend` and `agents/resume` and the operator's `claims/{token}/suspend`,
// `claims/{token}/resume` and `claims/{token}/forget-session` stay registered only to refuse a
// released caller, 410 ROUTE_REMOVED with what to do instead, as the removed child route does.
// The refusal reads no body and changes nothing of the claim.
func TestTheRemovedSuspensionRoutesAnswerRouteRemoved(t *testing.T) {
	const reason = "This route is removed: Legion has no suspend, resume or forget-session action any more. " +
		"To stop an issue's work, move the issue to backlog in Dispatch; move it back to todo to start it again. " +
		"To end one agent, stop it. To start an agent again, retry it; to start it in a new session, ask for a fresh session."
	h := freshSessionHarness(t, &phaseRestarter{})
	token := readyImplementer(t, h)
	asController := func(route string) *httptest.ResponseRecorder {
		return askAgentAction(t, h, route, "LEGION-209", claim.RoleImplementer)
	}
	asOperator := func(route string) *httptest.ResponseRecorder {
		return h.operator(http.MethodPost, route, nil)
	}
	for _, ask := range []struct {
		route string
		post  func(string) *httptest.ResponseRecorder
	}{
		{"/legion/v1/agents/suspend", asController},
		{"/legion/v1/agents/resume", asController},
		{"/legion/v1/operator/claims/" + string(token) + "/suspend", asOperator},
		{"/legion/v1/operator/claims/" + string(token) + "/resume", asOperator},
		{"/legion/v1/operator/claims/" + string(token) + "/forget-session", asOperator},
	} {
		t.Run(ask.route, func(t *testing.T) {
			refusedSaying(t, ask.post(ask.route), http.StatusGone, "ROUTE_REMOVED", reason)
			if got := h.stored(token); got.State != supervise.StateReady || got.Session != "ses_implementer" {
				t.Fatalf("after the refusal the claim is %s on session %q, want it ready on ses_implementer as before", got.State, got.Session)
			}
			if stops := h.runtime.CallsOf("Stop"); len(stops) != 0 {
				t.Fatalf("the refusal stopped the agent's process %d times, want none", len(stops))
			}
		})
	}
	for _, route := range []string{
		"POST /legion/v1/agents/suspend", "POST /legion/v1/agents/resume",
		"POST /legion/v1/operator/claims/{token}/suspend", "POST /legion/v1/operator/claims/{token}/resume",
		"POST /legion/v1/operator/claims/{token}/forget-session",
	} {
		if _, removed := RemovedRoutes()[route]; !removed {
			t.Errorf("RemovedRoutes holds no %s", route)
		}
	}
}
