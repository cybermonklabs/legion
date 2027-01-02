package daemon

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const (
	smwBranch      = "LEGION-537"
	smwMoved       = "LEGION-538"
	smwOutside     = "LEGION-539"
	smwMovedMember = "LEGION-540"
	smwThrough     = "LEGION-541"
	smwForeign     = "OTHER-541"
)

// TestTheStopWalkKeepsAnIssueThatMovedWithinTheStoppedTreeAfterTheStop moves, after the stop of
// gcStopped, smwMoved from beneath the closed intermediate gcMiddle to smwBranch, a second branch
// beneath gcStopped, and smwOutside, a root of its own when the stop committed, to smwBranch too.
// smwMoved and its child smwMovedMember stood beneath gcStopped at the stop, so the walk marks them;
// smwOutside joined after it, so the walk leaves it out. smwThrough stood at the stop beneath
// smwForeign, an issue of another project beneath gcStopped that the walk does not pass through, and
// moves to smwBranch too: the walk did not reach it at the stop, so it leaves it out as well.
func TestTheStopWalkKeepsAnIssueThatMovedWithinTheStoppedTreeAfterTheStop(t *testing.T) {
	t.Parallel()
	board := &gcBoard{issues: map[string]*gcBoardIssue{}, events: map[gcEventKey]json.RawMessage{}, nextID: 7000}
	board.put(gcParent, "in_progress", "", true)
	board.put(gcStopped, "in_progress", gcParent, false)
	board.put(gcMiddle, record.DoneStatus, gcStopped, false)
	board.put(smwBranch, record.DoneStatus, gcStopped, false)
	board.put(smwMoved, "in_progress", "", true)
	board.put(smwMovedMember, "in_progress", smwMoved, false)
	board.put(smwOutside, "in_progress", "", true)
	board.reparent(smwMoved, gcMiddle)
	board.store(smwOutside, "issue.created", gcPerson, map[string]any{"key": smwOutside, "title": smwOutside, "status": "in_progress",
		"rank": "Y", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "parent": nil})
	board.put(smwForeign, "in_progress", gcStopped, false)
	board.put(smwThrough, "in_progress", "", true)
	board.reparent(smwForeign, gcStopped)
	board.reparent(smwThrough, smwForeign)
	board.setStatus(gcStopped, "backlog")
	move := board.store(gcStopped, "issue.updated", gcPerson, map[string]any{"key": gcStopped, "title": gcStopped,
		"status": "backlog", "rank": "V", "labels": []string{}, "resolved_repo": gcRepo, "changed": []string{"status"}, "parent": gcParent})
	board.reparent(smwMoved, smwBranch)
	board.reparent(smwOutside, smwBranch)
	board.reparent(smwThrough, smwBranch)
	targets, _, joined, err := workflow.StopWalk(t.Context(), board, "LEGION", gcStopped, false, move.Event)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(targets)
	slices.Sort(joined)
	if want := sortedKeys([]string{smwMoved, smwMovedMember}); !slices.Equal(targets, want) {
		t.Errorf("the stop of %s at event %d marks %v, want %v: an issue beneath it at the stop that moved within its subtree since is a recipient",
			gcStopped, move.Event, targets, want)
	}
	if want := []string{smwOutside, smwThrough}; !slices.Equal(joined, want) {
		t.Errorf("the stop of %s at event %d answers %v as joined after it, want %v", gcStopped, move.Event, joined, want)
	}
}

// TestAVerificationParkReachesAnIssueThatMovedWithinTheParkedTreeAfterIt is review round 3's cutoff
// case on the issue worker: the project's controller parks gcStopped, verifying, to backlog. When
// that park committed, smwMoved ran beneath the closed intermediate gcMiddle, so Dispatch wrote it a
// notice, and smwOutside ran as a root outside gcStopped's tree. After the park both move beneath
// smwBranch, a second branch beneath gcStopped, in Dispatch alone or also in this daemon's records.
// smwMoved's notice is lost: only the park's move reaches the daemon. The park's walk must still
// reach smwMoved, which only moved within the subtree: it ends stopped by gcStopped with its claim
// released and its session ended. smwOutside, which joined the subtree after the park, runs on
// untouched. The grandchild beneath gcMiddle shows that the park's walk reaches the tree at all.
func TestAVerificationParkReachesAnIssueThatMovedWithinTheParkedTreeAfterIt(t *testing.T) {
	t.Parallel()
	for _, recorded := range []bool{false, true} {
		where := "Dispatch alone"
		if recorded {
			where = "Dispatch and the records"
		}
		t.Run("moved in "+where, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
			r.board.put(smwBranch, record.DoneStatus, gcStopped, false)
			r.runningRoot(smwMoved, "", "Y3")
			r.runningRoot(smwOutside, "", "Y4")
			r.board.store(smwOutside, "issue.created", gcPerson, map[string]any{"key": smwOutside, "title": smwOutside,
				"status": "in_progress", "rank": "Y", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "parent": nil})
			r.board.reparent(smwMoved, gcMiddle)
			r.recordUnder(smwMoved, gcMiddle)
			verifying := r.running(gcStopped, gcParent, gcParent, "V")
			verifying.Phase, verifying.Status, verifying.DispatchStatus = phase.Verifying, "testing", "testing"
			putOutboxIssue(t, r.pool, r.records, verifying)
			r.board.setStatus(gcStopped, "testing")
			if got := readIssue(t, r.pool, gcStopped); got == nil || got.Phase != phase.Verifying || got.Status != "testing" {
				t.Fatalf("premise: %s is seeded as %+v, want it verifying at testing", gcStopped, got)
			}
			move := r.localMove("backlog", gcManager, string(claim.RoleController))
			r.joinAfterStop(smwMoved, smwBranch, recorded)
			r.joinAfterStop(smwOutside, smwBranch, recorded)
			r.read(move)
			for _, stage := range []string{"after the controller's park, whose notice to " + smwMoved + " was lost", "after the daemon's walk"} {
				if stage == "after the daemon's walk" {
					r.walk()
				}
				if got := readIssue(t, r.pool, gcStopped); got == nil || got.Phase != phase.Verifying || !record.VerificationParked(*got) {
					t.Fatalf("premise: %s after the controller's park stands as %+v, want its verification parked", gcStopped, got)
				}
				r.requireGrandchildStopped(stage)
				r.requireRootStopped(stage, smwMoved)
				r.requireJoinedUntouched(stage, smwOutside)
			}
		})
	}
}
