package sessions

import "testing"

func TestStatusOfMapsEveryDispatchStatus(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		dispatch string
		status   Status
		ok       bool
	}{
		{"triage", Backlog, true},
		{"icebox", Backlog, true},
		{"backlog", Backlog, true},
		{"todo", Workflow, true},
		{"in_progress", Workflow, true},
		{"testing", Workflow, true},
		{"needs_review", Workflow, true},
		{"retro", Workflow, true},
		{"done", Closed, true},
		{"verifying", "", false},
		{"", "", false},
		{"Todo", "", false},
	} {
		if status, ok := StatusOf(c.dispatch); status != c.status || ok != c.ok {
			t.Errorf("StatusOf(%q) = %q, %v; want %q, %v", c.dispatch, status, ok, c.status, c.ok)
		}
	}
}
