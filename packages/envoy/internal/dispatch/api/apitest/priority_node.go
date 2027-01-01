//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func CreateTestPriority(t *testing.T, handler http.Handler, body map[string]any, login string) displaymodel.Priority {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v2/priorities", body, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("create priority %v: status=%d body=%s", body["id"], response.Code, response.Body.String())
	}
	return DecodeBody[displaymodel.Priority](t, response)
}

func ListTestPriorities(t *testing.T, handler http.Handler) []displaymodel.PriorityRow {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/priorities", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list the priorities: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[displaymodel.Priorities](t, response).Priorities
}

func ReadTestPriority(t *testing.T, handler http.Handler, id string) displaymodel.Priority {
	t.Helper()
	for _, row := range ListTestPriorities(t, handler) {
		if row.ID == id {
			return row.Priority
		}
	}
	t.Fatalf("no live priority %q is listed", id)
	return displaymodel.Priority{}
}
