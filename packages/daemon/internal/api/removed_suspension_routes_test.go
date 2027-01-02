package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestTheRemovedSuspensionRoutesAnswerRouteRemoved(t *testing.T) {
	t.Parallel()
	const reason = "This route is removed: stop an agent with stop, start it again in its session with retry, or start it in a new session with fresh_session."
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
