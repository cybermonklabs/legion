//go:build testhooks

package apitest

import (
	"net/http"
	"strconv"
	"testing"
)

func CreateListedIssues(t *testing.T, handler http.Handler, project string, count int) []string {
	t.Helper()
	if response := DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": project, "name": project,
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	keys := make([]string, count)
	for index := range keys {
		keys[index] = CreateIssue(t, handler, map[string]any{
			"project": project, "title": project + " listed issue " + strconv.Itoa(index), "force": true,
		}, "alice").Key
	}
	return keys
}
