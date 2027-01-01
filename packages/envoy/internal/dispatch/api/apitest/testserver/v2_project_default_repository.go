//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func V2ProjectMembers(t *testing.T, handler http.Handler, project string) map[string]json.RawMessage {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects?limit=200", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/projects: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, row := range apitest.DecodeBody[core.PageForTest[map[string]json.RawMessage]](t, response).Items {
		if string(row["key"]) == `"`+project+`"` {
			return row
		}
	}
	t.Fatalf("project %s is not in GET /api/v2/projects: %s", project, response.Body.String())
	return nil
}
