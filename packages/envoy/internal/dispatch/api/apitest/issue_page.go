//go:build testhooks

package apitest

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func CreateListedIssues(t *testing.T, handler http.Handler, project string, count int) []string {
	t.Helper()
	if response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": project, "name": project,
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	keys := make([]string, count)
	for index := range keys {
		response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": project + " listed issue " + strconv.Itoa(index), "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %d: status=%d body=%s", index, response.Code, response.Body.String())
		}
		keys[index] = DecodeBody[model.Issue](t, response).Key
	}
	return keys
}
