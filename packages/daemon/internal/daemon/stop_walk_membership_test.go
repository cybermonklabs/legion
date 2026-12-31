package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestAStopLeavesAMemberThatMovedOutBeforeTheStop puts a running tree below an
// issue known to Dispatch alone. When a member leaves the tree in Dispatch, the
// source's backlog move still ends the work of the root and the member that
// stayed. The relocated member keeps its run even while its daemon record still
// puts it in that tree.
func TestAStopLeavesAMemberThatMovedOutBeforeTheStop(t *testing.T) {
	t.Parallel()
	const (
		root   = "LEGION-573"
		left   = "LEGION-574"
		stayed = "LEGION-575"
	)
	r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
	r.board.put(gcLink, record.DoneStatus, gcStopped, false)
	r.runningRoot(root, gcLink, "Y4")
	r.runningMember(left, root, "Y5")
	r.runningMember(stayed, root, "Y6")
	for _, key := range []string{left, stayed} {
		if _, err := r.pool.Exec(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
			values ('LEGION', $1, now(), 'admission')`, key); err != nil {
			t.Fatalf("open the flow run of %s: %v", key, err)
		}
	}
	r.board.reparent(left, gcUnrelated)
	if link := readIssue(t, r.pool, gcLink); link != nil {
		t.Fatalf("premise: %s has a daemon record: %+v", gcLink, link)
	}
	if member := readIssue(t, r.pool, left); member == nil || member.Tree != root || member.Parent == nil || *member.Parent != root {
		t.Fatalf("premise: %s stands as %+v, want it still recorded in and below %s", left, member, root)
	}

	r.read(r.localMove("backlog", gcPerson, ""))

	const stage = "after the source's backlog move"
	r.requireRootStopped(stage, root)
	r.requireGrandchildStopped(stage)
	if member := readIssue(t, r.pool, stayed); member == nil || member.StoppedBy != gcStopped {
		t.Errorf("%s: %s stands as %+v, want its stop by %s", stage, stayed, member, gcStopped)
	}
	if open, ends := r.openFlowRuns(stayed), r.sessionEnds(stayed, 0); open != 0 || ends == 0 {
		t.Errorf("%s: %s has %d open runs and %d requests to end its session, want its run and session ended", stage, stayed, open, ends)
	}
	r.requireUntouched(stage, left, "")
	if open, ends := r.openFlowRuns(left), r.sessionEnds(left, 0); open != 1 || ends != 0 {
		t.Errorf("%s: %s moved out before the stop, but has %d open runs and %d requests to end its session, want 1 and 0", stage, left, open, ends)
	}
	if fence, found := r.stopsSeen(left)[gcStopped]; found {
		t.Errorf("%s: %s took the stop at sequence %d despite moving out before it", stage, left, fence.BySeq)
	}
}

// TestAStopReachesAMemberThatMovedUnderItBeforeTheStop moves a running sibling
// under the source in Dispatch, then stops the source. The issue worker has
// yet to read the new parent or the moved member's own stop notice.
func TestAStopReachesAMemberThatMovedUnderItBeforeTheStop(t *testing.T) {
	t.Parallel()
	r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
	if _, err := r.pool.Exec(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
		values ('LEGION', $1, now(), 'admission')`, gcSibling); err != nil {
		t.Fatalf("open the flow run of %s: %v", gcSibling, err)
	}
	r.board.reparent(gcSibling, gcStopped)
	if member := readIssue(t, r.pool, gcSibling); member == nil || member.Tree != gcParent || member.Parent == nil || *member.Parent != gcParent {
		t.Fatalf("premise: %s stands as %+v, want it still recorded next to %s", gcSibling, member, gcStopped)
	}

	r.read(r.localMove("backlog", gcPerson, ""))

	const stage = "after the source's backlog move"
	r.requireGrandchildStopped(stage)
	r.requireUntouched(stage, gcParent, "")
	r.requireUntouched(stage, gcUnrelated, "")
	if member := readIssue(t, r.pool, gcSibling); member == nil || member.StoppedBy != gcStopped {
		t.Errorf("%s: %s stands as %+v, want its stop by %s", stage, gcSibling, member, gcStopped)
	}
	if open, ends := r.openFlowRuns(gcSibling), r.sessionEnds(gcSibling, 0); open != 0 || ends != 1 {
		t.Errorf("%s: %s has %d open runs and %d requests to end its session, want 0 and 1", stage, gcSibling, open, ends)
	}
	if releases := releasesOf(t, r.pool, gcSibling, claim.RoleImplementer); len(releases) != 1 {
		t.Errorf("%s: %s has release rows %+v, want exactly one", stage, gcSibling, releases)
	}
}
