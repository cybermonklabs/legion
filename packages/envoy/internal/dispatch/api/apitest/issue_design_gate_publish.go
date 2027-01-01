//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func PublishDesignGatesResponse(t *testing.T, handler http.Handler, issueKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return AgentRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issueKey+"/design-gates", body, "agent-token")
}

func SetIssueStatus(t testing.TB, handler http.Handler, issueKey, status string) {
	t.Helper()
	ChangeIssue(t, handler, issueKey, map[string]string{"status": status}, "alice")
}

func IssueEventTypes(t *testing.T, handler http.Handler, issueKey string) []string {
	t.Helper()
	types := []string{}
	for _, event := range IssueEvents(t, handler, issueKey) {
		types = append(types, event.Type)
	}
	return types
}
