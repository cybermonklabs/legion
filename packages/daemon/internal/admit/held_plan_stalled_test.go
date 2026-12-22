package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheWaitingLineNamesPlanHoldsAndBlockedChildren(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	records := claimStore(t, pool)
	approved := 1
	treeOf := func(root, rank string, hold *record.Hold) {
		t.Helper()
		issue := quietRootRecord(root, rank, phase.Admitted)
		if hold != nil {
			issue.Phase, issue.Hold, issue.Status, issue.DispatchStatus = phase.Held, hold, "needs_review", "needs_review"
		}
		putIssue(t, pool, issue)
		seedLifecycle(t, pool, root)
		if record.KeepsSlot(issue) {
			takeSlot(t, pool, root)
		}
		seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "artifact-" + root, LatestVersion: 1,
			ApprovedVersion: &approved, EverOpened: true})
		seedMirror(t, pool, root, issue.Status)
		seedClaim(t, records, root, root, claim.RoleArchitect, supervise.StateIdle)
	}
	blockedChild := func(root, child, rank, blocker string) {
		t.Helper()
		seedQuietChild(t, pool, root, child, rank, phase.Admitted, "todo")
		seedMirrorChild(t, pool, child, "todo", root, blocker)
		seedMirror(t, pool, blocker, "in_progress")
	}

	const control, controlChild = "LEGION-600", "LEGION-601"
	seedQuietRoot(t, pool, control, "A", phase.AwaitingPerson)
	seedGate(t, pool, record.DesignGate{Issue: control, ArtifactID: "artifact-" + control, LatestVersion: 1,
		ApprovedVersion: &approved, EverOpened: true})
	seedMirror(t, pool, control, "in_progress")
	seedClaim(t, records, control, control, claim.RoleArchitect, supervise.StateIdle)
	blockedChild(control, controlChild, "A1", "LEGION-609")
	const heldParent, heldChild = "LEGION-610", "LEGION-611"
	treeOf(heldParent, "B", &record.Hold{From: phase.Retro, Reason: record.HoldForChildren})
	blockedChild(heldParent, heldChild, "B1", "LEGION-619")
	const stopped = "LEGION-620"
	treeOf(stopped, "C", &record.Hold{From: phase.Merging, Reason: record.HoldTaskStopped})

	facts, slots := passFacts(t, pool)
	words := passWords(t, pool, facts, slots)
	for key, want := range map[string]record.HeldReason{
		heldParent: record.HeldChildrenBeforeRetro, stopped: record.HeldTaskStopped,
		heldChild: record.HeldDispatchBlocker, controlChild: record.HeldRootAwaitingPerson,
	} {
		if got := words[key]; got != want {
			t.Fatalf("the line leaves %s behind for %q, want %q", key, got, want)
		}
	}
}
