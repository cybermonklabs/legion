//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func ReadChecksV2(t *testing.T, handler http.Handler, issue string) apitest.IssueResults {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/checks", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/checks: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	return apitest.IssueResults{Issue: issue, Checks: apitest.DecodeBody[core.PageForTest[displaymodel.CheckBlock]](t, response).Items}
}
