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

// The hold an owner's plan makes silences no tree (silencedTree): a task that was stopped
// (task_stopped) stands on an issue that has had its start and stands in held, which the rule
// reads as stopped before it reads any word (lineHolds.waitsByDesign, its last clause). So a quiet
// tree of it is told. A parent whose retro waits on its open child (the default task's terminal
// child wait, awaiting_children) waits by design, and so does that child, which a Dispatch blocker
// holds, so the parent's tree is silent.
//
// The control is a tree whose root waits on a person, with a child at admitted that the same
// Dispatch blocker shape holds: every issue of it waits by design, so it is silent, and a pass
// that names the stopped task's tree is a pass that still leaves a waiting tree alone.
func TestAHoldOfAPlanIsNoWaitByDesign(t *testing.T) {
	t.Parallel()
	bound := deploymentBound(t, "")
	pool := migratedPool(t)
	admission := quiet(t, 4)
	admission.UseStalledTreeNotice(bound)
	registerController(t, pool)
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
	seedTerminalRetroWait(t, pool, heldParent, heldChild)
	seedGate(t, pool, record.DesignGate{Issue: heldParent, ArtifactID: "artifact-" + heldParent, LatestVersion: 1,
		ApprovedVersion: &approved, EverOpened: true})
	seedMirror(t, pool, heldParent, "in_progress")
	seedClaim(t, records, heldParent, heldParent, claim.RoleArchitect, supervise.StateIdle)
	blockedChild(heldParent, heldChild, "B1", "LEGION-619")
	const stopped = "LEGION-620"
	treeOf(stopped, "C", &record.Hold{From: phase.Merging, Reason: record.HoldTaskStopped})

	// The terminal child wait, owner stop and person wait do not make a working project.
	const working = "LEGION-630"
	seedQuietRoot(t, pool, working, "D", phase.Implementing)
	seedClaim(t, records, working, working, claim.RoleImplementer, supervise.StateWorking)

	// The premise, read from the one walk the measure reads (record.Waiting's second answer): each
	// held root reads the word of its hold, the held parent's child the Dispatch blocker that
	// holds it, and the control's child its root's wait on a person, each a wait by design.
	facts, slots := passFacts(t, pool)
	words := passWords(t, pool, facts, slots)
	for key, want := range map[string]record.HeldReason{
		heldParent: record.HeldAwaitingChildren, stopped: record.HeldTaskStopped,
		heldChild: record.HeldDispatchBlocker, controlChild: record.HeldRootAwaitingPerson,
	} {
		if got := words[key]; got != want {
			t.Fatalf("the line leaves %s behind for %q, want %q", key, got, want)
		}
	}

	settled := settleMovements(t, pool, control, controlChild, heldParent, heldChild, stopped)
	admission.now = func() time.Time { return settled.Add(bound + time.Hour) }
	tick(t, pool, admission, "holds of a plan")

	if got, want := stalledRoots(t, pool), []string{stopped}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the controller was told of %v, want %v: the default integration task has a real child wait, not an obsolete hold", got, want)
	}
}
