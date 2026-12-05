package admit

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tester's red test of INFRA-4730 at 18e43fc9, for question A of
// dispatch://INFRA-4730/comment/c36b5b81-f601-4d5d-a01a-d465bc964d4d, ruled a defect in
// dispatch://INFRA-4730/comment/b3757738-1eff-4cd1-b134-89bd4c37f642: "The holds_gate marks that a
// pass made in the unlink's window exist only because of the row's count ... The refusal, for good
// or by the parent rule, takes each such mark back." Item 3 of
// dispatch://INFRA-4730/comment/e5082925-c761-4013-a0ac-391d17ef3727: "A row refused for good
// undoes every count it made: the named issue's, and, for unlink, any count it made on the unlinked
// children." The controller's backlog with children unlink on LEGION-1 counts LEGION-1 out of
// work, and its members stay in work, as Dispatch would leave them unlinked; LEGION-2 and LEGION-4
// then read as roots and are marked as holding their own gates. No member starts a phase in the
// window. Dispatch refuses the row for good, so nothing is unlinked: LEGION-1 is back in work at
// the in_progress Dispatch shows, every member stands where it stood, and neither LEGION-2 nor
// LEGION-4 holds a gate of its own.
func TestAnUnlinkRowRefusedForGoodTakesBackTheGateMarksOfItsWindow(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
	stood := gateMarkPhases(t, rig)
	for _, key := range []string{ownerChild, ownerSibling} {
		if got := issue(t, rig.pool, key); got.HoldsGate {
			t.Fatalf("premise: %s holds its own gate before the unlink call", key)
		}
	}
	if refusal := ansCall(t, rig, "red9-unlink", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.UnlinkArgument}); refusal != nil {
		t.Fatalf("premise: the unlink backlog was refused")
	}
	row := ansOneRow(t, rig, ownerRoot)
	ansLog(t, rig, "after the unlink call")
	mark := irrLastID(t, rig)
	tick(t, rig.pool, rig.admission, "red9-window")
	ansLog(t, rig, "after a pass in the unlink's window")
	for _, r := range irrRowsAfter(t, rig, mark) {
		if start, ok := r.payload.(record.SuperviseRequest); ok && start.Op == "start" && (r.issue == ownerChild || r.issue == ownerSibling) {
			t.Fatalf("premise: the pass in the unlink's window started a phase of %s: %s", r.issue, irrDescribe(r))
		}
	}
	ansFact(t, rig, fmt.Sprintf("status-moved:%s:%d", ownerRoot, row.id), intake.MovedSettled{Issue: ownerRoot, Row: row.id, Kept: false})
	ansLog(t, rig, "after the refusal for good")
	if got := issue(t, rig.pool, ownerRoot); !record.InLegionsWork(got) || got.Status != "in_progress" {
		t.Errorf("%s after its unlink row was refused for good = %s %s (Dispatch %s), want it back in work at the in_progress Dispatch shows",
			ownerRoot, got.Phase, got.Status, got.DispatchStatus)
	}
	for _, key := range gateMarkMembers {
		if got := issue(t, rig.pool, key); !record.InLegionsWork(got) || got.Phase != stood[key] || got.Status != "in_progress" {
			t.Errorf("%s after the refused unlink = %s %s, want it in work in %s at in_progress as before", key, got.Phase, got.Status, stood[key])
		}
	}
	for _, key := range []string{ownerChild, ownerSibling} {
		if got := issue(t, rig.pool, key); got.HoldsGate {
			t.Errorf("%s holds its own gate (issues.holds_gate) after the unlink row that made it read as a root was refused for good, want the mark taken back: it never ran as a root in Dispatch", key)
		}
	}
	ansAssertPassStartsNothingUnderOneOut(t, rig, "red9-pass")
}
