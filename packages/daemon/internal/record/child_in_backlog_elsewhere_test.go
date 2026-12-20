package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A5's rule that a parked child holds nothing, read over a child some other tree of the daemon
// recorded. Whether a child is open is a question about the child — does a record of it exist,
// and has that record left the workflow — and not about which tree holds that record: a child
// parked in another tree is as parked as one parked in this one, and no tree will do its work,
// so reading it as open would hold its Dispatch parent's close for ever.
//
// A child no tree records at all is the opposite case and stays open in backlog or triage: it is
// work the architect filed and has not released yet, which is exactly what the parent's close
// must wait for.
func TestAChildInBacklogInAnotherTreeHoldsNothing(t *testing.T) {
	const parent, parkedElsewhere, unrecorded, otherTree = "LEGION-500", "LEGION-501", "LEGION-502", "LEGION-600"
	parentKey := parent
	// The parked child's own record is another tree's: a person moved it under this parent on
	// Dispatch after that tree parked it, and workflow's leave recorded it at phase done there.
	parked := Issue{Key: parkedElsewhere, Tree: otherTree, Parent: &parentKey, Project: "LEGION", Phase: phase.Done, Status: "backlog"}
	if childHoldsClose(DispatchIssueRow{Key: parkedElsewhere, Project: "LEGION", Status: "backlog", Parent: parent}, &parked) {
		t.Fatalf("%s, parked in %s, holds the close of %s, want nothing: the tree that parked it is not the question", parkedElsewhere, otherTree, parent)
	}
	if !childHoldsClose(DispatchIssueRow{Key: unrecorded, Project: "LEGION", Status: "backlog", Parent: parent}, nil) {
		t.Fatalf("%s, recorded by no tree, holds nothing of the close of %s, want it open", unrecorded, parent)
	}
}
