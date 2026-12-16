package daemon

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// No accepted-ancestor hold (plan v73's p-tree, deleted by #9523): a child under a parent the
// daemon has accepted runs and passes. The booted daemon walks its root through its steps to the
// architect's sign-off, its retro and merging; its architect then files a child in Dispatch and
// sets it todo with set_child_todo, which answers 200 rather than CHILD_UNDER_ACCEPTED_PARENT.
// The child starts its first phase in the root's tree, the state holds it nowhere, and its
// planner's pass moves it into implementing while the root still stands in merging. The controls:
// childstep.Todo refusing a child under a root in retro or merging, which fails the route's 200,
// and the waiting line holding such a child at admitted, which fails its start.
func TestShowNoAcceptedAncestorHoldAChildUnderASignedOffRootRunsAndPasses(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRig(t)
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	root := r.key
	r.awaitIssue(root, "its sign-off and retro", inPhase(phase.Merging))

	architect := r.worker(claim.RoleArchitect)
	child := r.fileChild(architect, "Bolts tighten under the widgets")
	status, body := childrenTodo(r.d, architect.grant(), child)
	if status != http.StatusOK {
		t.Fatalf("set_child_todo of %s under %s, which stands in merging = %d %s, want 200", child, root, status, body)
	}
	t.Logf("set_child_todo of %s under %s in merging: %d %s", child, root, status, body)
	r.awaitIssue(child, "set_child_todo under the signed-off root", func(issue api.Issue) error {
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
