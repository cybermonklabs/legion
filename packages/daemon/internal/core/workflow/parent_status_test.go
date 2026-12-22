package workflow

import "testing"

func TestDecideParentStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                                               string
		ownTasksOpen, graphKnown, descendantsOpen, checksPass, alreadyDone bool
		want                                                               ParentStatusDecision
	}{
		{name: "own task can write even with open descendants", ownTasksOpen: true, graphKnown: true, descendantsOpen: true, want: ParentStatusExecution},
		{name: "a pass cannot close over a descendant", graphKnown: true, descendantsOpen: true, checksPass: true, want: ParentStatusWaitForChild},
		{name: "verifying with all descendants done and a check failing", graphKnown: true, want: ParentStatusWaitForChecks},
		{name: "a missing graph read is not an empty graph", checksPass: true, want: ParentStatusNoWrite},
		{name: "last child closed and all checks pass", graphKnown: true, checksPass: true, want: ParentStatusWriteDone},
		{name: "repeated evaluation does not write again", graphKnown: true, checksPass: true, alreadyDone: true, want: ParentStatusNoWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecideParentStatus(tc.ownTasksOpen, tc.graphKnown, tc.descendantsOpen, tc.checksPass, tc.alreadyDone); got != tc.want {
				t.Fatalf("decision = %q, want %q", got, tc.want)
			}
		})
	}
}
