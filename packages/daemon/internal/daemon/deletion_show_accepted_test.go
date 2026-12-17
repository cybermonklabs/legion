package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// No accepted-ancestor hold (plan v73's p-tree, deleted by #9523): a child under a parent the
// daemon has accepted runs and passes. The booted daemon walks its root through its steps to the
// architect's sign-off, its retro and merging; its architect then files a child in Dispatch, which
// Dispatch creates in triage, and sets it todo in Dispatch itself (design row 14, R35). The child
// starts its first phase in the root's tree, the state holds it nowhere, and its planner's pass
// moves it into implementing while the root still stands in merging. The control: the waiting line
// holding a child under a root in retro or merging at admitted, which fails its start.
func TestShowNoAcceptedAncestorHoldAChildUnderASignedOffRootRunsAndPasses(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRig(t)
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	root := r.key
	r.awaitIssue(root, "its sign-off and retro", inPhase(phase.Merging))

	architect := r.worker(claim.RoleArchitect)
	child := r.fileTriageChild(architect, "Bolts tighten under the widgets")
	r.architectTodo(architect, child)
	r.awaitIssue(child, "its architect's todo under the signed-off root", func(issue api.Issue) error {
		if issue.Phase != phase.Planning || issue.Tree != root {
			return fmt.Errorf("%s stands at %s in the tree of %s, want planning in the tree of %s", child, issue.Phase, issue.Tree, root)
		}
		return nil
	})
	if state := r.d.state(); state.Issues[root].Phase != phase.Merging {
		t.Fatalf("%s stands at %s once %s started, want merging: the child must start under an accepted parent", root, state.Issues[root].Phase, child)
	} else {
		for _, held := range state.Admission.Held {
			if held.Issue == child {
				t.Fatalf("the state holds %s as %s by %v, want it held nowhere", child, held.Reason, held.HeldBy)
			}
		}
	}

	r.stepOf(child, claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	if got := r.d.state().Issues[root].Phase; got != phase.Merging {
		t.Fatalf("%s stands at %s after its child's planner passed, want merging", root, got)
	}
}
