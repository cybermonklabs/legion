//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// PrioritiesTarget asks for every live priority, up to the 200 rows of a page, and for both faults with
// their issues. PrioritySummaryTarget asks for the counts of the faults alone.
const (
	PrioritiesTarget      = "/api/v2/priorities?limit=200&include=fault_issues"
	PrioritySummaryTarget = "/api/v2/priorities?limit=0"
)

func ReadPriorities(t *testing.T, handler http.Handler, target string) displaymodel.Priorities {
	t.Helper()
	return DecodePriorities(t, ReadPrioritiesResponse(t, handler, target).Body.Bytes())
}

// DecodePriorities reads an answer of GET /api/v2/priorities. The counts by project and by priority
// and the issues of a fault are nil where the answer leaves them out.
func DecodePriorities(t *testing.T, body []byte) displaymodel.Priorities {
	t.Helper()
	page := DecodeAnswer[struct {
		displaymodel.Priorities
		Items []displaymodel.PriorityRow `json:"items"`
	}](t, body)
	page.Priorities.Priorities = page.Items
	return page.Priorities
}

func ReadPrioritiesResponse(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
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
	key := CreateIssue(t, handler, body, "alice").Key
	if status != "" {
		MoveTestIssue(t, handler, key, status, "alice")
	}
	return key
}

func MoveTestIssue(t *testing.T, handler http.Handler, key, status, login string) {
	t.Helper()
	ChangeIssue(t, handler, key, map[string]any{"status": status}, login)
}
