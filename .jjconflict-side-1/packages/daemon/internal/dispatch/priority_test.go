package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

// An issue's own priority is Dispatch's integer from 0 (P0) to 3 (P3), or null for none: the
// listing and the issue's row both carry it as Dispatch answers it, and a summary made an Issue
// keeps it.
func TestListAndDetailCarryTheIssuesOwnPriority(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		switch {
		case r.URL.Path == "/api/v1/issues":
			writeJSON(t, w, []map[string]any{
				{"key": "LEGION-1", "status": "todo", "rank": "a", "priority": 0},
				{"key": "LEGION-2", "status": "todo", "rank": "b", "priority": nil},
				{"key": "LEGION-3", "status": "todo", "rank": "c", "priority": 3},
			})
		case r.URL.Path == "/api/v2/issues/LEGION-4" && r.URL.RawQuery == "exclude=artifacts":
			writeJSON(t, w, map[string]any{"key": "LEGION-4", "status": "todo", "rank": "d", "priority": 1})
		default:
			t.Fatalf("request = %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
	level := func(n int) *int { return &n }

	issues, err := client.ListIssues(context.Background(), "LEGION", nil)
	if err != nil {
		t.Fatalf("list issues: %v", err)
	}
	want := []*int{level(0), nil, level(3)}
	if len(issues) != len(want) {
		t.Fatalf("listed issues = %#v, want three", issues)
	}
	for i, issue := range issues {
		if !reflect.DeepEqual(issue.Priority, want[i]) {
			t.Fatalf("the priority of %s = %v, want %v as the listing answered it", issue.Key, issue.Priority, want[i])
		}
		if made := issue.Issue(); !reflect.DeepEqual(made.Priority, want[i]) {
			t.Fatalf("%s made an Issue carries priority %v, want %v", issue.Key, made.Priority, want[i])
		}
	}
	issue, err := client.IssueRow(context.Background(), "LEGION-4")
	if err != nil {
		t.Fatalf("read issue: %v", err)
	}
	if !reflect.DeepEqual(issue.Priority, level(1)) {
		t.Fatalf("the priority of LEGION-4 = %v, want 1 as the row answered it", issue.Priority)
	}
}
