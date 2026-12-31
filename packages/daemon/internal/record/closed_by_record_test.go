package record

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestTheRecordClosesAChildOutsideTheWorkflowUnlessTheMirrorIsAheadWithAnotherStatus(t *testing.T) {
	t.Parallel()
	const child = "LEGION-301"
	working := issueFixture(child)
	working.Phase, working.Status, working.DispatchStatus, working.LastDispatchSeq = phase.Testing, "testing", "testing", 1
	closed := working
	closed.Phase, closed.Status = phase.Done, "done"
	applied := closed
	applied.DispatchStatus, applied.LastDispatchSeq = "done", 2
	reopened := closed
	reopened.Status, reopened.DispatchStatus, reopened.LastDispatchSeq = "in_progress", "in_progress", 2
	todoRoot := closed
	todoRoot.DispatchStatus = "todo"
	todoMember := todoRoot
	todoMember.Tree = "LEGION-200"
	for _, tc := range []struct {
		name   string
		row    DispatchIssueRow
		record *Issue
		want   bool
	}{
		{name: "no record: ChildOpen judges the child by its row alone",
			row: DispatchIssueRow{Key: child, Status: "testing", Seq: 1}, want: false},
		{name: "a record in the workflow: ChildOpen judges the child",
			row: DispatchIssueRow{Key: child, Status: "testing", Seq: 1}, record: &working, want: false},
		{name: "a record at phase done whose status a person's move reopened, the mirror at the record's own sequence and status: a reopen the record applied",
			row: DispatchIssueRow{Key: child, Status: "in_progress", Seq: 2}, record: &reopened, want: false},
		{name: "a record outside the workflow, the mirror at the record's own sequence and status: the daemon's own close",
			row: DispatchIssueRow{Key: child, Status: "testing", Seq: 1}, record: &closed, want: true},
		{name: "a record outside the workflow, the mirror ahead with another status: a reopen that intake has not applied",
			row: DispatchIssueRow{Key: child, Status: "todo", Seq: 2}, record: &closed, want: false},
		{name: "a record outside the workflow, the mirror ahead with the same status: no newer status",
			row: DispatchIssueRow{Key: child, Status: "testing", Seq: 2}, record: &closed, want: true},
		{name: "a record outside the workflow and ahead of the mirror: a later status the record applied",
			row: DispatchIssueRow{Key: child, Status: "testing", Seq: 1}, record: &applied, want: true},
		{name: "a closed member whose record applied todo, the mirror ahead with todo: a reopen the record cannot tell from its own todo",
			row: DispatchIssueRow{Key: child, Status: "todo", Seq: 2}, record: &todoMember, want: false},
		{name: "a closed member whose record applied todo, the mirror at the record's own sequence with todo",
			row: DispatchIssueRow{Key: child, Status: "todo", Seq: 1}, record: &todoMember, want: true},
		{name: "a closed root whose record applied todo, the mirror ahead with todo: the root's own record closes it",
			row: DispatchIssueRow{Key: child, Status: "todo", Seq: 2}, record: &todoRoot, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := closedByRecord(tc.row, tc.record); got != tc.want {
				t.Fatalf("closedByRecord of the mirror's %s at sequence %d = %t, want %t", tc.row.Status, tc.row.Seq, got, tc.want)
			}
		})
	}
}
