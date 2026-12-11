package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// closedByRecord is the record's own close of a child, which childWaits reads before ChildOpen
// reads the status that the mirror shows. The record closes a child whose own status is out of
// the workflow, because the daemon's own close changes neither the record's Dispatch status nor
// its sequence, and the mirror can still show the child active. A mirror row that is ahead of the
// record with a status other than the one the record last took from Dispatch can be a reopen that
// intake has not applied yet, so the record does not close that child. A closed member's newer
// in-workflow or unknown reading also needs ChildOpen when it matches the last applied status
// (ClosedMemberReading). The event log must distinguish a consumed change or daemon echo from a
// person's move away and back. A root's own record still closes it.
// The row of a record ahead of the mirror fails if closedByRecord drops its child.Behind(row.Seq)
// term. There, the record has applied a later Dispatch status (done at sequence 2) than the mirror
// row shows (testing at sequence 1). The row is not ahead of the record, so the record closes the
// child. Without the term, the other status alone keeps the child open, and the child holds its
// parent. The row of a record at phase done that a person's move reopened fails without the
// record-status test (OutOfWorkflow(child.Status)): its phase alone puts it outside the workflow,
// so the record would close a child whose reopen it has applied, and that child would hold no
// parent.
func TestTheRecordClosesAChildOutsideTheWorkflowUnlessTheMirrorIsAheadWithAnotherStatus(t *testing.T) {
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
	testingMember := closed
	testingMember.Tree = "LEGION-200"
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
		{name: "a closed member whose record applied testing, the mirror ahead with testing: the reading needs its source",
			row: DispatchIssueRow{Key: child, Status: "testing", Seq: 2}, record: &testingMember, want: false},
		{name: "a closed member whose record applied testing, the mirror ahead with an unknown status",
			row: DispatchIssueRow{Key: child, Status: "future_status", Seq: 2}, record: &testingMember, want: false},
		{name: "a closed member whose record applied testing, the mirror at the record's own sequence",
			row: DispatchIssueRow{Key: child, Status: "testing", Seq: 1}, record: &testingMember, want: true},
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
