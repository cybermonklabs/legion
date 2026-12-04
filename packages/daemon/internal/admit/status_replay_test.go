package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestAStatusDecisionWritesAgainAfterItsRowEnded(t *testing.T) {
	t.Parallel()
	r := r10Rig(t)
	r.person(ownerChild, "backlog")
	r.person(ownerRoot, "backlog")
	r.person(ownerChild, "icebox")
	first := r.call("return", intake.StatusCallIssue{Key: ownerChild, Status: "todo", Parent: intake.IncludeArgument})
	r.send(&first)
	if len(first.steps) != 2 {
		t.Fatalf("the original request did not send a plan for the parent and the child: %+v", first.steps)
	}
	later := r.call("stop", intake.StatusCallIssue{Key: ownerChild, Status: "icebox"})
	r.send(&later)
	r.answer(&later)
	if later.row.id == 0 || !later.written || r.queued(&later) || len(later.changes) != 0 {
		t.Fatalf("premise: the later call must finish without a Dispatch write: %+v", later)
	}
	r.step(&first, first.steps[0])
	r.namedStep(&first, "taken")
	landed := r.dispatch[ownerChild]
	if landed.status != "todo" {
		t.Fatalf("premise: the dropped request must write todo, got %s", landed.status)
	}
	// A daemon that restarted after the send cannot receive the old HTTP response.
	// Only the persisted decision and the stream echo can queue the new write.
	r.drain()
	got := r.dispatch[ownerChild]
	if got.status != "icebox" || got.seq <= landed.seq {
		t.Fatalf("the later decision was not written again after the dropped request: Dispatch=%s at %d, want icebox after %d", got.status, got.seq, landed.seq)
	}
	if issue := issue(t, r.pool, ownerChild); issue.Status != got.status || issue.StatusOwner != 0 {
		t.Fatalf("after the replay the record has %s owned by %d, want %s without an owner", issue.Status, issue.StatusOwner, got.status)
	}
}
