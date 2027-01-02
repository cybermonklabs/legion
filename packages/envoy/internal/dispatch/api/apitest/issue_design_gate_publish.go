//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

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
