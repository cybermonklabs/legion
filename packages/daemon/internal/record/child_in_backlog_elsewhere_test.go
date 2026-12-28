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

	waits := childWaits(&passChain{issues: issues}, children, records, nil)
	wait, waiting := waits[parent]
	if !waiting {
		t.Fatalf("the judgement of %s = %+v, want it waiting on the child no tree records", parent, waits)
	}
	if len(wait.Open) != 1 || wait.Open[0].Key != unrecorded {
		t.Fatalf("the open children of %s = %+v, want %s alone: %s is parked, and the tree that parked it is not the question",
			parent, wait.Open, unrecorded, parkedElsewhere)
	}
}
