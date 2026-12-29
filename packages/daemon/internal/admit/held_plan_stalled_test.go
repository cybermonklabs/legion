package admit

import (
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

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
	const stopped = "LEGION-620"
	treeOf(stopped, "C", &record.Hold{From: phase.Merging, Reason: record.HoldTaskStopped})

	const working = "LEGION-630"
	seedQuietRoot(t, pool, working, "D", phase.Implementing)
	seedClaim(t, records, working, working, claim.RoleImplementer, supervise.StateWorking)

	facts, slots := passFacts(t, pool)
	words := passWords(t, pool, facts, slots)
	for key, want := range map[string]record.HeldReason{
		stopped: record.HeldTaskStopped, controlChild: record.HeldRootAwaitingPerson,
	} {
		if got := words[key]; got != want {
			t.Fatalf("the line leaves %s behind for %q, want %q", key, got, want)
		}
	}

	settled := settleMovements(t, pool, control, controlChild, stopped)
	admission.now = func() time.Time { return settled.Add(bound + time.Hour) }
	tick(t, pool, admission, "holds of a plan")

	if got, want := stalledRoots(t, pool), []string{stopped}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the controller was told of %v, want %v: a stopped task is no wait by design, and a tree whose root waits on a person is", got, want)
	}
}
