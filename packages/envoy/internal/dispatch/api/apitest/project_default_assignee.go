//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

type ProjectDefaultAssigneeRow struct {
	Project  string `json:"project"`
	Assignee string `json:"assignee"`
}

func CreateDefaultAssigneeProject(t *testing.T, handler http.Handler, key, name string) {
	t.Helper()
	if response := DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": key, "name": name,
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
}

func PutDefaultAssignee(t *testing.T, handler http.Handler, project string, assignee any) ProjectDefaultAssigneeRow {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/"+project,
		map[string]any{"default_assignee": assignee}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("put default assignee %v: status=%d body=%s", assignee, response.Code, response.Body.String())
	}
	patched := DecodeBody[struct {
		Key             string `json:"key"`
		DefaultAssignee string `json:"default_assignee"`
	}](t, response)
	return ProjectDefaultAssigneeRow{Project: patched.Key, Assignee: patched.DefaultAssignee}
}
