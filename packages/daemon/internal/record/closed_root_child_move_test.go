package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A closed child whose close echo the record applied reads the same whether a newer move is in
// the mirror alone or has reached the record too. Two different answers move a running parent
// into awaiting_children and back out again on one move of the child.
func TestAClosedChildReadsTheSameBeforeAndAfterAMoveReachesItsRecord(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-780", "LEGION-781"
	for _, tc := range []struct{ name, tree, handedOverFrom string }{
		{name: "member", tree: parent},
		{name: "tree of its own", tree: child},
		{name: "carried orphan", tree: child, handedOverFrom: parent},
	} {
		for _, status := range []string{"in_progress", "testing", "future_status", "todo"} {
			t.Run(tc.name+"/"+status, func(t *testing.T) {
				closed := Issue{Key: child, Tree: tc.tree, Parent: ParentOf(parent), HandedOverFrom: tc.handedOverFrom,
					Phase: phase.Done, Status: DoneStatus, DispatchStatus: DoneStatus, LastDispatchSeq: 41}
				mirror := DispatchIssueRow{Key: child, Parent: parent, Status: status, Seq: 42}
				// The record after the move's event, without the legion label: admission records the
				// status (admit's recordObservation) and nothing re-admits the child.
				applied := closed
				applied.Status, applied.DispatchStatus, applied.LastDispatchSeq = status, status, mirror.Seq
				if before, after := ChildOpen(mirror, &closed), ChildOpen(mirror, &applied); before != after {
					t.Fatalf("ChildOpen = %t while the move to %s is in the mirror alone and %t once it reaches the record", before, status, after)
				}
			})
		}
	}
}
