package api

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestTheReleaseRecordsRouteAnswersRouteRemoved(t *testing.T) {
	t.Parallel()
	const reason = "This route is removed: the daemon releases no issue pod that a claim holds, so it keeps no release records, and nothing replaces this read."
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
