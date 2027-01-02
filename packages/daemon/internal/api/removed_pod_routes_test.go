package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestTheRemovedPodRoutesAnswerRouteRemoved(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	grant := controllerGrant(t, h).GrantID
	token, _ := h.launch("LEGION-208", claim.RoleImplementer)
	post := func(route string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return h.request(http.MethodPost, route, body, nil) }
	}
	for _, ask := range []struct {
		route, reason string
		send          func() *httptest.ResponseRecorder
	}{
		{"POST /legion/v1/issues/pod-update", podRouteRemoved,
			post("/legion/v1/issues/pod-update", PodUpdateRequest{GrantID: grant, Issue: "LEGION-208"})},
		{"POST " + issuePodDeletePath, podRouteRemoved,
			post(issuePodDeletePath, PodDeleteRequest{GrantID: grant, Issue: "LEGION-208", Reason: "stuck"})},
		{"POST /legion/v1/claims/ready-for-update", podRouteRemoved,
			post("/legion/v1/claims/ready-for-update", claim.ReadyForUpdateRequest{ClaimToken: token, SessionID: "ses_implementer", Round: "r1"})},
		{"POST " + issueRetryPath,
			"This route (POST /legion/v1/issues/retry) is removed: the daemon no longer stops the starts of an issue for its failures. To start an agent again, use retry with its claim.",
			post(issueRetryPath, IssueRetryRequest{GrantID: grant, All: true})},
		{"GET /legion/v1/operator/project/move",
			"This route (GET /legion/v1/operator/project/move) is removed: every project runs on actors, so no project moves.",
			func() *httptest.ResponseRecorder {
				return h.operator(http.MethodGet, "/legion/v1/operator/project/move", nil)
			}},
	} {
		t.Run(ask.route, func(t *testing.T) {
			refusedSaying(t, ask.send(), http.StatusGone, "ROUTE_REMOVED", ask.reason)
			if _, removed := RemovedRoutes()[ask.route]; !removed {
				t.Errorf("RemovedRoutes holds no %s", ask.route)
			}
		})
	}
	if stops := h.runtime.CallsOf("Stop"); len(stops) != 0 {
		t.Fatalf("the refusals stopped an agent's process %d times, want none", len(stops))
	}
}
