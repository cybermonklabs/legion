package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Ruling aff4c8bd, defect 2: "when a dropped row's request lands after the row that dropped it
// has ended, the later caller's decision is written again at the newest sequence. If Dispatch
// refuses it, the later caller is told." The controller's icebox drops its earlier todo with
// parent include and ends without a write, since Dispatch already shows icebox. The dropped
// request then lands, so the icebox is queued again. A person moves the issue before that row
// is sent, so Dispatch refuses the row at the caller's reading (ISSUE_CHANGED). The controller
// is told once that its icebox is not set.
func TestC11ARefusedReplayOfTheLaterDecisionTellsItsCaller(t *testing.T) {
	t.Parallel()
	r := r10Rig(t)
	r.person(ownerChild, "backlog")
	r.person(ownerRoot, "backlog")
	r.person(ownerChild, "icebox")
	first := r.call("return", intake.StatusCallIssue{Key: ownerChild, Status: "todo", Parent: intake.IncludeArgument})
	r.send(&first)
	if len(first.steps) != 2 {
		t.Fatalf("premise: the original request did not send a plan for the parent and the child: %+v", first.steps)
	}
	later := r.call("stop", intake.StatusCallIssue{Key: ownerChild, Status: "icebox"})
	r.send(&later)
	r.answer(&later)
	if later.row.id == 0 || !later.written || r.queued(&later) || len(later.changes) != 0 {
		t.Fatalf("premise: the later call must finish without a Dispatch write: %+v", later)
	}
	r.step(&first, first.steps[0])
	r.namedStep(&first, "taken")
	if landed := r.dispatch[ownerChild]; landed.status != "todo" {
		t.Fatalf("premise: the dropped request must write todo, got %s", landed.status)
	}
	var replay orderRequest
	for _, row := range ansStatusRows(t, r.ownerRig, ownerChild) {
		if row.id > later.row.id && row.write.Status == "icebox" && row.write.Call == string(intake.SetStatusCall) {
			replay = orderRequest{key: ownerChild, row: row}
		}
	}
	if replay.row.id == 0 {
		t.Fatalf("premise: the landed request queued no new icebox row of the controller's: %+v", ansStatusRows(t, r.ownerRig, ownerChild))
	}
	// A person's backlog lands in Dispatch after the replay's reading; its event has not reached
	// the daemon when the row is sent, so the row still stands at its fence and Dispatch refuses it.
	moved := r.dispatch[ownerChild]
	moved.status, moved.seq = "backlog", moved.seq+1
	moved.humanSeq = moved.seq
	r.dispatch[ownerChild] = moved
	if moved.humanSeq <= replay.row.write.ObservedSeq || !r.queued(&replay) {
		t.Fatalf("premise: the person's backlog at %d is not after the replay's reading %d, or the replay row is gone", moved.humanSeq, replay.row.write.ObservedSeq)
	}
	r.deliver(&replay)
	if replay.refusal != "changed" {
		t.Fatalf("premise: Dispatch did not refuse the replayed icebox at the caller's reading: refusal %q, written %t", replay.refusal, replay.written)
	}
	var told int
	for _, row := range irrRowsAfter(t, r.ownerRig, replay.row.id) {
		if notice, ok := row.payload.(record.ControllerNotice); ok && row.issue == ownerChild && notice.Kind == "message-refused" {
			told++
		}
	}
	if told != 1 {
		t.Errorf("the controller was told %d times of the refused replay of its icebox on %s (row %d), want once", told, ownerChild, replay.row.id)
	}
}
