//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func SupersessionBody(earlier, reason string) map[string]any {
	return map[string]any{
		"supersedes": earlier, "reason": reason,
		"earlier_context": map[string]string{"branch": "main", "environment": "Original gateway"},
		"later_context":   map[string]string{"branch": "main", "environment": "Repaired gateway"},
	}
}

func RecordBranchResultAsPerson(t *testing.T, handler http.Handler, issue, person string, body map[string]any) displaymodel.CheckResult {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body, person)
	if response.Code != http.StatusCreated {
		t.Fatalf("record result as %s: %d %s", person, response.Code, response.Body.String())
	}
	return DecodeBody[RecordedResult](t, response).Result
}
