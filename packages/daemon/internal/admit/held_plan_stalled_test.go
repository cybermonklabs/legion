package admit

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A hold of an owner's plan silences no tree (silencedTree). A parent held before its retro for
// the issues beneath it (children_before_retro) stands on an issue that has had its start and
// stands in held, which the rule reads as stopped before it reads any word
// (lineHolds.waitsByDesign, its last clause), as it reads a parent that waits in accepting for its
// children. So a quiet tree of it is told. The held parent's child waits on a Dispatch blocker, a
// wait by design, so the parent alone is what names its tree.
//
// The control is a tree whose root waits on a person, with a child at admitted that the same
// Dispatch blocker shape holds: every issue of it waits by design, so it is silent, and a pass
// that names the tree of a plan's hold is a pass that still leaves a waiting tree alone.
func TestAHoldOfAPlanIsNoWaitByDesign(t *testing.T) {
	t.Parallel()
	bound := deploymentBound(t, "")
	pool := migratedPool(t)
	admission := quiet(t, 4)
	admission.UseStalledTreeNotice(bound)
	registerController(t, pool)
	records := claimStore(t, pool)
	approved := 1
	treeOf := func(root, rank string, seed func(record.Issue) record.Issue) {
		t.Helper()
		issue := quietRootRecord(root, rank, phase.Admitted)
		issue.Status, issue.DispatchStatus = "needs_review", "needs_review"
		issue = seed(issue)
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
	treeOf(heldParent, "B", func(issue record.Issue) record.Issue {
		issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
		putIssue(t, pool, issue)
		return issue
	})
	blockedChild(heldParent, heldChild, "B1", "LEGION-619")

	// This case distinguishes waits from stops in a project that can still move.
	// The held parent and the person waiting above do not make a working project by themselves.
	const working = "LEGION-630"
	seedQuietRoot(t, pool, working, "D", phase.Implementing)
	seedClaim(t, records, working, working, claim.RoleImplementer, supervise.StateWorking)

	// The premise, read from the one walk the measure reads (record.Waiting's second answer): each
	// held root reads the word of its hold, the held parent's child the Dispatch blocker that
	// holds it, and the control's child its root's wait on a person, each a wait by design.
	facts, slots := passFacts(t, pool)
	words := passWords(t, pool, facts, slots)
	for key, want := range map[string]record.HeldReason{
		heldParent: record.HeldChildrenBeforeRetro,
		heldChild:  record.HeldDispatchBlocker, controlChild: record.HeldRootAwaitingPerson,
	} {
		if got := words[key]; got != want {
			t.Fatalf("the line leaves %s behind for %q, want %q", key, got, want)
		}
	}

	settled := settleMovements(t, pool, control, controlChild, heldParent, heldChild)
	admission.now = func() time.Time { return settled.Add(bound + time.Hour) }
	tick(t, pool, admission, "holds of a plan")

	if got, want := stalledRoots(t, pool), []string{heldParent}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the controller was told of %v, want %v: a held parent is no wait by design, and a tree whose root waits on a person is", got, want)
	}
}
