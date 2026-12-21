package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// An older plugin's read_release_records still posts its claim, that claim's secret and a window
// to the release-records route. The daemon keeps no release records, so the route stays only to
// refuse the call: 410 ROUTE_REMOVED with a reason the older tool shows its agent. It reads no
// body, so a call with no body or with one that does not decode gets the same answer, and
// RemovedRoutes declares the route removed.
func TestTheReleaseRecordsRouteAnswersRouteRemoved(t *testing.T) {
	const reason = "This route is removed: the daemon releases no issue pod that a claim holds, so it keeps no release records to read."
	h := newHarness(t)
	token, bootToken := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(bootToken, "ses_implementer")
	for _, tc := range []struct {
		name string
		body any
	}{
		{"an older plugin's read", map[string]string{"claimToken": string(token), "secret": registered.Secret, "since": "2026-11-01T12:00:00Z"}},
		{"no body", nil},
		{"a body that does not decode", "{"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusedSaying(t, h.request(http.MethodPost, "/legion/v1/claims/release-records", tc.body, nil), http.StatusGone, "ROUTE_REMOVED", reason)
		})
	}
	if _, removed := RemovedRoutes()["POST /legion/v1/claims/release-records"]; !removed {
		t.Error("RemovedRoutes holds no POST /legion/v1/claims/release-records")
	}
}

func TestTheRemovedTaskStopRouteDoesNotReadTheRequest(t *testing.T) {
	h := newHarness(t)
	const route = "/legion/v1/tasks/stop"
	response := h.request(http.MethodPost, route, "{", nil)
	refusedSaying(t, response, http.StatusGone, "ROUTE_REMOVED", "This route is removed: Legion stops no single task of a plan. To stop the issue, move it to backlog in Dispatch or remove its legion label.")
}
