package record

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestAClosedChildReadsTheSameBeforeAndAfterAMoveReachesItsRecord(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-780", "LEGION-781"
	for _, tc := range []struct{ name, tree, handedOverFrom string }{
		{name: "member", tree: parent},
		{name: "tree of its own", tree: child},
		{name: "handed over", tree: child, handedOverFrom: parent},
	} {
		for _, status := range []string{"in_progress", "testing", "future_status", "todo"} {
			t.Run(tc.name+"/"+status, func(t *testing.T) {
				closed := Issue{Key: child, Tree: tc.tree, Parent: ParentOf(parent), HandedOverFrom: tc.handedOverFrom,
					Phase: phase.Done, Status: DoneStatus, DispatchStatus: DoneStatus, LastDispatchSeq: 41}
				mirror := DispatchIssueRow{Key: child, Parent: parent, Status: status, Seq: 42}
				applied := closed
				applied.Status, applied.DispatchStatus, applied.LastDispatchSeq = status, status, mirror.Seq
				if before, after := ChildOpen(mirror, &closed), ChildOpen(mirror, &applied); before != after {
					t.Fatalf("ChildOpen = %t while the move to %s is in the mirror alone and %t once it reaches the record", before, status, after)
				}
			})
		}
	}
}
