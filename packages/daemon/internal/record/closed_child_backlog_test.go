package record

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestARecordedChildMovedToBacklogOrTriageDoesNotHoldItsParentBeforeItsEvent(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-770", "LEGION-771"
	for _, tree := range []string{parent, child} {
		for _, status := range []string{"backlog", "triage"} {
			t.Run(tree+"/"+status, func(t *testing.T) {
				recorded := Issue{Key: child, Tree: tree, Parent: ParentOf(parent), Phase: phase.Done,
					Status: DoneStatus, DispatchStatus: DoneStatus, LastDispatchSeq: 41}
				mirror := DispatchIssueRow{Key: child, Parent: parent, Status: status, Seq: 42}
				if ChildOpen(mirror, &recorded) {
					t.Fatalf("a recorded child moved to %s holds its parent before its event; this move does not reopen the child's workflow", status)
				}
				recorded.Status, recorded.DispatchStatus, recorded.LastDispatchSeq = status, status, mirror.Seq
				if ChildOpen(mirror, &recorded) {
					t.Fatalf("a recorded child moved to %s holds its parent after its event", status)
				}
			})
		}
	}
}
