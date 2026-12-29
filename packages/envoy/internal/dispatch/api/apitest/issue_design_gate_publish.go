//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func PublishDesignGatesResponse(t *testing.T, handler http.Handler, issueKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return AgentRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issueKey+"/design-gates", body, "agent-token")
}

func SetIssueStatus(t *testing.T, handler http.Handler, issueKey, status string) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issueKey,
		map[string]string{"status": status}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("move %s to %s: status=%d body=%s", issueKey, status, response.Code, response.Body.String())
	}
}

func IssueEventTypes(t *testing.T, handler http.Handler, issueKey string) []string {
	t.Helper()
	types := []string{}
	for _, event := range IssueEvents(t, handler, issueKey) {
		types = append(types, event.Type)
	}
	return types
}

func SupersededByEdit(t *testing.T, handler http.Handler, artifactID, markdown string, approved int) *displaymodel.SupersededApproval {
	t.Helper()
	superseded := EditAdviceDocument(t, handler, artifactID, markdown).SupersededApproval
	if superseded == nil || superseded.ApprovedVersion != approved || superseded.Version != approved+1 {
		t.Fatalf("superseded_approval = %#v, want version %d superseding the approval of %d",
			superseded, approved+1, approved)
	}
	return superseded
}
