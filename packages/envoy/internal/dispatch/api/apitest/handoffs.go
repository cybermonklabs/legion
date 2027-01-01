//go:build testhooks

package apitest

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// HandoffWriteV2 is the address of a handoff write on issue under /api/v2, and its body: the write
// names the issue as a member of the body, or else in its path.
func HandoffWriteV2(inBody bool, issue string, body map[string]any) (string, map[string]any) {
	if !inBody {
		return "/api/v2/issues/" + issue + "/handoffs", body
	}
	sent := maps.Clone(body)
	sent["issue"] = issue
	return "/api/v2/handoffs", sent
}

func PostHandoff(t *testing.T, handler http.Handler, issueKey, phase, body string) *httptest.ResponseRecorder {
	t.Helper()
	return SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/handoffs/"+phase, map[string]any{
		"actor": SessionActor(), "body": body,
	})
}

func RecordedHandoff(t *testing.T, handler http.Handler, issueKey, phase, body string) model.HandoffSummary {
	t.Helper()
	response := PostHandoff(t, handler, issueKey, phase, body)
	if response.Code != http.StatusCreated {
		t.Fatalf("write %s handoff: status=%d body=%s", phase, response.Code, response.Body.String())
	}
	return DecodeBody[model.HandoffSummary](t, response)
}
