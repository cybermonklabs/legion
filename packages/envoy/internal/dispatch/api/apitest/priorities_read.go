//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ReadPriorities(t *testing.T, handler http.Handler, query string) displaymodel.Priorities {
	t.Helper()
	return DecodeBody[displaymodel.Priorities](t, ReadPrioritiesResponse(t, handler, query))
}

func ReadPrioritiesResponse(t *testing.T, handler http.Handler, query string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/v1/priorities"
	if query != "" {
		target += "?" + query
	}
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return response
}

func BacklogRow(t *testing.T, body displaymodel.Priorities, key string) model.PriorityIssue {
	t.Helper()
	for _, issue := range body.PriorityWorkParked.Issues {
		if issue.Key == key {
			return issue
		}
	}
	t.Fatalf("the work in backlog or icebox draws no row for %s: %v", key, FaultKeys(body.PriorityWorkParked.Issues))
	return model.PriorityIssue{}
}

func FaultKeys(issues []model.PriorityIssue) []string {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, issue.Key)
	}
	return keys
}

func SeedPriorityIssue(t *testing.T, handler http.Handler, project, title, status, parent string, advances []string) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	if len(advances) > 0 {
		body["advances"] = advances
	}
	key := CreateAdvancingIssue(t, handler, body, "alice").Key
	if status != "" {
		MoveTestIssue(t, handler, key, status, "alice")
	}
	return key
}

func MoveTestIssue(t *testing.T, handler http.Handler, key, status, login string) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
		map[string]any{"status": status}, login)
	if response.Code != http.StatusOK {
		t.Fatalf("move %s to %s: status=%d body=%s", key, status, response.Code, response.Body.String())
	}
}
