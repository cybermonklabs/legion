package admit

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ControlsR10 (INFRA-4730 round 10 tester): ruling ff4ca7f1 item 1, "A drop, an answer and a
// refusal each undo a count only while their row still owns it." The controller's backlog with
// children include on LEGION-1 (row 1) counts backlog on LEGION-2; the controller's icebox on
// LEGION-2 (row 2) then owns LEGION-2's count. A plain backlog on LEGION-1 drops row 1, which must
// leave row 2's icebox count on LEGION-2. Once row 3 (the plain backlog) is refused for good and
// LEGION-1 is back in work, LEGION-2 must still stand at the icebox row 2 counts, which is still
// queued, and no pass may start it.
func TestR10ADropOfAnEarlierRowLeavesTheCountALaterRowOwns(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
	if refusal := ansCall(t, rig, "r10-first", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.IncludeArgument}); refusal != nil {
		t.Fatalf("premise: the include backlog on %s was refused", ownerRoot)
	}
	first := ansOneRow(t, rig, ownerRoot)
	if refusal := ansCall(t, rig, "r10-child", intake.StatusCallIssue{Key: ownerChild, Status: "icebox"}); refusal != nil {
		t.Fatalf("premise: the icebox on %s was refused", ownerChild)
	}
	second := ansOneRow(t, rig, ownerChild)
	if got := issue(t, rig.pool, ownerChild); got.Status != "icebox" || got.StatusOwner != second.id {
		t.Fatalf("premise: %s after its icebox = %s owned by row %d, want icebox owned by row %d", ownerChild, got.Status, got.StatusOwner, second.id)
	}
	ansLog(t, rig, "after row 2")
	if refusal := ansCall(t, rig, "r10-third", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog"}); refusal != nil {
		t.Fatalf("premise: the plain backlog on %s was refused", ownerRoot)
	}
	third := ansOneRow(t, rig, ownerRoot)
	if third.id == first.id {
		t.Fatalf("premise: the plain backlog left row 1 queued")
	}
	ansLog(t, rig, "after the drop of row 1")
	if got := issue(t, rig.pool, ownerChild); got.Status != "icebox" || got.StatusOwner != second.id {
		t.Errorf("%s after the drop of row %d = %s owned by row %d (Dispatch %s), want the icebox owned by row %d: a drop undoes only the counts its row still owns",
			ownerChild, first.id, got.Status, got.StatusOwner, got.DispatchStatus, second.id)
	}
	mark := irrLastID(t, rig)
	root := issue(t, rig.pool, ownerRoot)
	ansFact(t, rig, fmt.Sprintf("status-moved:%s:%d", ownerRoot, third.id), intake.MovedSettled{Issue: ownerRoot, Row: third.id, Kept: false,
		Shown: []record.StatusObservation{{MovedStatus: record.MovedStatus{Issue: ownerRoot, Status: root.DispatchStatus}, Seq: root.LastDispatchSeq}}})
	rig.deliverStatusWrites(ownerRoot)
	tick(t, rig.pool, rig.admission, "r10-pass")
	ansLog(t, rig, "after row 3's refusal for good and a pass")
	if got := issue(t, rig.pool, ownerChild); got.Status != "icebox" || record.InLegionsWork(got) {
		t.Errorf("%s after row 3's refusal and a pass = %s %s (Dispatch %s), want the icebox row %d counts, out of work: row 2 is still queued",
			ownerChild, got.Phase, got.Status, got.DispatchStatus, second.id)
	}
	for _, row := range irrRowsAfter(t, rig, mark) {
		if start, ok := row.payload.(record.SuperviseRequest); ok && row.issue == ownerChild && start.Op == "start" {
			t.Errorf("a start of %s's %s was queued while row %d's icebox is still queued: %s", ownerChild, start.Role, second.id, irrDescribe(row))
		}
	}
}

// Check ownership before any send guard can hide the earlier row taking it.
func TestR10AReturnKeepsTheNewerPhaseStatusOwner(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
	stopped := rig.write(ownerNephew, "backlog", "")
	if refusal := ansCall(t, rig, "r10-return", intake.StatusCallIssue{Key: ownerNephew, Status: "todo", Seq: stopped.Seq}); refusal != nil {
		t.Fatalf("return refused: %v", refusal)
	}
	var call, phase ansRow
	for _, row := range ansStatusRows(t, rig, ownerNephew) {
		switch {
		case row.write.CallFenced() && row.write.Status == "todo":
			call = row
		case row.write.Call == "" && row.write.TracksCount && row.write.Status == "in_progress":
			phase = row
		}
	}
	if call.id == 0 || phase.id <= call.id || phase.write.After != call.id {
		t.Fatalf("missing return row followed by its phase write: return=%+v phase=%+v", call, phase)
	}
	if got := issue(t, rig.pool, ownerNephew); got.Status != phase.write.Status || got.StatusOwner != phase.id {
		t.Errorf("%s counts %s with owner %d; want %s owned by the newer phase row %d, not the return row %d",
			ownerNephew, got.Status, got.StatusOwner, phase.write.Status, phase.id, call.id)
	}
}
