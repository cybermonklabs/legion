package workflow

import "testing"

func TestChildFirstStartPending(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		phase  Phase
		status string
		want   bool
	}{
		{"first start", Admitted, "todo", true},
		{"triage", Admitted, "triage", false},
		{"backlog", Admitted, "backlog", false},
		{"not a start signal", Admitted, "in_progress", false},
		{"Todo replay after first start", Planning, "todo", false},
		{"same Todo after completion", Done, "todo", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ChildFirstStartPending(tc.phase, tc.status); got != tc.want {
				t.Fatalf("phase %q, status %q: first start pending = %t, want %t", tc.phase, tc.status, got, tc.want)
			}
		})
	}
}
