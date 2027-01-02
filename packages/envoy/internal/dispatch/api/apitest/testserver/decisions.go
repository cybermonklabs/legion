//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func ReadIssueDecisions(t *testing.T, handler http.Handler, key string) nodes.IssueDecisionsForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/decisions", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/%s/decisions: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[nodes.IssueDecisionsForTest](t, response)
}

func ReadDecidedRows(t *testing.T, handler http.Handler, key string) []displaymodel.Decision {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"/decisions?limit=200", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/decisions: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Items []displaymodel.Decision `json:"items"`
	}](t, response).Items
}
