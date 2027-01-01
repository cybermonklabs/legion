//go:build testhooks

package issuestest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func V1ListedIssues(t *testing.T, handler http.Handler, query string) []displaymodel.IssueSummary {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues?%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)
}
