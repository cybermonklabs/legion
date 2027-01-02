package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestAClosedChildsCheckFailureReachesOnlyTheArchitectThatOwnsItsRemedy(t *testing.T) {
	t.Parallel()
	if !validNoticeKind(ClosedCheckFailedNotice) {
		t.Fatalf("the %s kind is not on the architect's list, so the parent architect that owns a closed child's remedy is never told of its fail", ClosedCheckFailedNotice)
	}
	if class, classed := ControllerNoticeClass(ClosedCheckFailedNotice); classed {
		t.Fatalf("the %s kind is classed %q for the controller, so the controller would be sent a copy of a fail after a close", ClosedCheckFailedNotice, class)
	}
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	notice := Notice{Kind: ClosedCheckFailedNotice, Role: claim.RoleArchitect, Reason: "Dispatch recorded failure result-9 at commit c0de."}
	if _, err := NewOutboxRow("ACME-1", ControllerNotice{Kind: ClosedCheckFailedNotice, Reason: notice.Reason}, at); err == nil {
		t.Fatal("a controller notice of a fail after a close is taken, and the controller's automatic feeds are only creation, close and priority change")
	}
	proof := ClosedChildNoticeProof{Parent: "ACME-1", ParentTask: "default", Tree: "ACME-1", Generation: 2,
		CloseEvent: 40, CloseSeq: 7, ResultEvent: 41, ResultSeq: 8, ResultID: "result-9"}
	written := ClosedChildCheckNotice{Notice: notice, Proof: proof}
	row, err := NewOutboxRow("ACME-2", written, at)
	if err != nil {
		t.Fatalf("the closed child's check notice the daemon writes for its parent's architect is refused: %v", err)
	}
	stored, err := DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("the stored closed-child check notice does not read back: %v", err)
	}
	if got, ok := stored.(ClosedChildCheckNotice); !ok || !reflect.DeepEqual(got, written) {
		t.Fatalf("the stored closed-child check notice reads back as %#v, want %#v: without its proof the delivery cannot read the close, the result and the parent's task again before it tells an architect", stored, written)
	}

	broken := map[string]func(*ClosedChildCheckNotice){
		"no proof":                         func(n *ClosedChildCheckNotice) { n.Proof = ClosedChildNoticeProof{} },
		"the controller's role":            func(n *ClosedChildCheckNotice) { n.Role = claim.RoleController },
		"the child as its own parent":      func(n *ClosedChildCheckNotice) { n.Proof.Parent = "ACME-2" },
		"a result no later than the close": func(n *ClosedChildCheckNotice) { n.Proof.ResultSeq = n.Proof.CloseSeq },
		"a re-held copy":                   func(n *ClosedChildCheckNotice) { n.ResendOf = 41 },
	}
	for name, breakIt := range broken {
		changed := written
		breakIt(&changed)
		if _, err := NewOutboxRow("ACME-2", changed, at); err == nil {
			t.Errorf("a closed-child check notice with %s is taken, so a role other than the owning parent's architect could be told a fail that no verified close of the child proves", name)
		}
	}
}
