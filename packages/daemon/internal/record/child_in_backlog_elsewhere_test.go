package record

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestAChildInBacklogInAnotherTreeHoldsNothing(t *testing.T) {
	t.Parallel()
	const parent, parkedElsewhere, unrecorded, otherTree = "LEGION-500", "LEGION-501", "LEGION-502", "LEGION-600"
	parentKey := parent
	issues := []Issue{{Key: parent, Tree: parent, Project: "LEGION", Phase: phase.Admitted, Status: "in_progress"}}
	children := map[string][]DispatchIssueRow{parent: {
		{Key: parkedElsewhere, Project: "LEGION", Status: "backlog", Parent: parent},
		{Key: unrecorded, Project: "LEGION", Status: "backlog", Parent: parent},
	}}
	records := map[string]Issue{parkedElsewhere: {Key: parkedElsewhere, Tree: otherTree, Parent: &parentKey,
		Project: "LEGION", Phase: phase.Done, Status: "backlog"}}

	waits := childWaits(&passChain{issues: issues}, children, records)
	wait, waiting := waits[parent]
	if !waiting {
		t.Fatalf("the judgement of %s = %+v, want it waiting on the child no tree records", parent, waits)
	}
	if len(wait.Open) != 1 || wait.Open[0].Key != unrecorded {
		t.Fatalf("the open children of %s = %+v, want %s alone: %s is parked, and the tree that parked it is not the question",
			parent, wait.Open, unrecorded, parkedElsewhere)
	}
}

func TestAnOpenStoppedChildDoesNotHoldItsParentsWork(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-500", "LEGION-501"
	pass := &passChain{issues: []Issue{{Key: parent, Tree: parent, Phase: phase.Implementing, Status: "in_progress"}}}
	children := map[string][]DispatchIssueRow{parent: {{Key: child, Parent: parent, Status: "in_progress"}}}
	for _, tc := range []struct {
		name, stoppedBy string
		wantOpen        bool
	}{
		{name: "working", wantOpen: true},
		{name: "stopped by its parent", stoppedBy: parent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := map[string]Issue{child: {
				Key: child, Tree: parent, Phase: phase.Implementing, Status: "in_progress", StoppedBy: tc.stoppedBy,
			}}
			waits := childWaits(pass, children, records)
			wait, held := waits[parent]
			if held != tc.wantOpen || held && (len(wait.Open) != 1 || wait.Open[0].Key != child) {
				t.Fatalf("childWaits = %+v, want parent held on %s: %t", waits, child, tc.wantOpen)
			}
		})
	}
}
