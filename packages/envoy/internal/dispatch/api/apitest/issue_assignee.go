//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type AssigneeIssue struct {
	Key      string  `json:"key"`
	Parent   *string `json:"parent"`
	Assignee *string `json:"assignee"`
}

func CreateAssigneeProject(t *testing.T, handler http.Handler) {
	t.Helper()
	if response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
}

func ExpectAssignee(t *testing.T, got *string, want string) {
	t.Helper()
	if want == "" {
		if got != nil {
			t.Fatalf("assignee = %q, want null", *got)
		}
		return
	}
	if got == nil {
		t.Fatalf("assignee = null, want %q", want)
	}
	if *got != want {
		t.Fatalf("assignee = %q, want %q", *got, want)
	}
}

func UnassignIssue(t *testing.T, handler http.Handler, key string) model.Issue {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
		map[string]any{"assignee": nil}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("clear the assignee of %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response)
}
