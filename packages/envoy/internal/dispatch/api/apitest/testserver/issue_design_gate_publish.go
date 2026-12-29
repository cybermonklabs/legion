//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func RecordedDesignGates(t *testing.T, handler http.Handler, issueKey string) []core.IssueDesignGateForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		DesignGates []core.IssueDesignGateForTest `json:"design_gates"`
	}](t, response).DesignGates
}
