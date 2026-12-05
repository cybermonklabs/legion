package admit

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestR11ARefusedLaterCallKeepsTheDecisionItReplaced is the tester's red test of INFRA-4730 at
// 7a780915. The controller's todo with parent=include on the child is sent. Its icebox call drops
// that row and ends with no write, since Dispatch already shows icebox, so issues.status_replay
// keeps the icebox while the dropped request can still land. A third call, backlog, is queued and
// Dispatch refuses it for good; its caller is told. The refusal's end of the decision
// (statusDecisionEnded) clears the whole replay, the icebox with it. So when the dropped request
// lands, its todo stands, the child is back in work, and the icebox call's caller is told nothing.
// Ruling dispatch://INFRA-4730/comment/aff4c8bd-789e-4a73-bc3f-07a43eb3c9ae: "So when a dropped
// row's request lands after the row that dropped it has ended, the later caller's decision is
// written again at the newest sequence. If Dispatch refuses it, the later caller is told." Ruling
// dispatch://INFRA-4730/comment/ff4ca7f1-3c9a-4bf3-a839-4d36eab28353, invariant 5: "No caller's
// decision ends unwritten without a refusal and a notice to that caller."
func TestR11ARefusedLaterCallKeepsTheDecisionItReplaced(t *testing.T) {
	t.Parallel()
	r := r10Rig(t)
	r.person(ownerChild, "backlog")
	r.person(ownerRoot, "backlog")
	r.person(ownerChild, "icebox")
	first := r.call("return", intake.StatusCallIssue{Key: ownerChild, Status: "todo", Parent: intake.IncludeArgument})
	r.send(&first)
	if len(first.steps) != 2 {
		t.Fatalf("premise: the first request did not send a plan for the parent and the child: %+v", first.steps)
	}
	stop := r.call("stop", intake.StatusCallIssue{Key: ownerChild, Status: "icebox"})
	r.send(&stop)
	r.answer(&stop)
	if stop.row.id == 0 || !stop.written || r.queued(&stop) || len(stop.changes) != 0 {
		t.Fatalf("premise: the icebox call must end without a Dispatch write: %+v", stop)
	}
	third := r.call("third", intake.StatusCallIssue{Key: ownerChild, Status: "backlog"})
	r.send(&third)
	if third.rejected || third.row.id == 0 || len(third.steps) != 1 {
		t.Fatalf("premise: the backlog call must queue and send its write: %+v", third)
	}
	r.namedStep(&third, "for-good")
	r.answer(&third)
	r.step(&first, first.steps[0])
	r.namedStep(&first, "taken")
	landed := r.dispatch[ownerChild]
	if landed.status != "todo" {
		t.Fatalf("premise: the dropped request must write todo, got %s", landed.status)
	}
	r.drain()
	got := r.dispatch[ownerChild]
	if got.status == "icebox" && got.seq > landed.seq {
		return
	}
	var told int
	for _, row := range irrRowsAfter(t, r.ownerRig, stop.row.id) {
		notice, ok := row.payload.(record.ControllerNotice)
		if ok && row.issue == ownerChild && notice.Kind == "message-refused" && strings.Contains(notice.Reason, "icebox on "+ownerChild) {
			told++
		}
	}
	if told == 0 {
		t.Errorf("invariant 5: after the refused backlog call, the dropped todo landed at %d and the icebox call's decision ended unwritten with no refusal and no notice: Dispatch=%s (seq=%d) record=%s",
			landed.seq, got.status, got.seq, issue(t, r.pool, ownerChild).Status)
	}
}
