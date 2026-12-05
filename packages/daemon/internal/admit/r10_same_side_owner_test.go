package admit

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ControlsR10 (INFRA-4730 round 10 tester): ruling ff4ca7f1 item 1, "Every writer of a counted
// status sets or clears its owner in the same transaction ... A path that changes a count and
// leaves the old owner in place is the same defect again." A person sets LEGION-5 to backlog; the
// controller's icebox on it (row 1) counts icebox and owns the count. Dispatch refuses row 1, and
// the refusal takes the record back to the backlog Dispatch shows, a move within one side of the
// workflow's edge (undoRefusedStatus writes the status alone). That write must leave no owner.
func TestR10ASameSideRefusalClearsTheOwnerOfTheCountItTakesBack(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	shown := rig.write(ownerNephew, "backlog", "")
	if got := issue(t, rig.pool, ownerNephew); got.Status != "backlog" || got.StatusOwner != 0 {
		t.Fatalf("premise: %s after the person's backlog = %s owned by row %d, want backlog with no owner", ownerNephew, got.Status, got.StatusOwner)
	}
	if refusal := ansCall(t, rig, "r10-icebox", intake.StatusCallIssue{Key: ownerNephew, Status: "icebox"}); refusal != nil {
		t.Fatalf("premise: the icebox on %s was refused", ownerNephew)
	}
	row := ansOneRow(t, rig, ownerNephew)
	if got := issue(t, rig.pool, ownerNephew); got.Status != "icebox" || got.StatusOwner != row.id {
		t.Fatalf("premise: %s after the icebox = %s owned by row %d, want icebox owned by row %d", ownerNephew, got.Status, got.StatusOwner, row.id)
	}
	ansFact(t, rig, fmt.Sprintf("status-refused:%s:%d", ownerNephew, row.id), intake.StatusRefused{Issue: ownerNephew, Row: row.id,
		Code: "PARENT_STATUS_CONFLICT", Generation: row.write.Generation, Entry: row.write.Entry, Returns: row.write.Returns,
		Status: row.write.Status, Controller: row.write.Controller,
		Shown: []record.StatusObservation{{MovedStatus: record.MovedStatus{Issue: shown.Key, Status: shown.Status}, Seq: shown.Seq}}})
	rig.deliverStatusWrites(ownerNephew)
	ansLog(t, rig, "after the refusal")
	if got := issue(t, rig.pool, ownerNephew); got.Status != "backlog" || got.StatusOwner != 0 || got.StatusUnlink {
		t.Errorf("%s after Dispatch refused row %d = %s owned by row %d (unlink %t; Dispatch %s), want the backlog Dispatch shows with no owner: the refused row no longer owns a count",
			ownerNephew, row.id, got.Status, got.StatusOwner, got.StatusUnlink, got.DispatchStatus)
	}
}
