package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// closedChildResend is the closed-child check notice of ACME-2, whose parent task of ACME-1 owns its
// remedy, counted as resends copies of row resendOf.
func closedChildResend(resends int, resendOf int64) ClosedChildCheckNotice {
	return ClosedChildCheckNotice{
		Notice: Notice{Kind: ClosedCheckFailedNotice, Role: claim.RoleArchitect,
			Reason: "Dispatch recorded failure 3b241101-e2bb-4255-8caf-4136c566a962 at commit c-1.", Resends: resends, ResendOf: resendOf},
		Proof: ClosedChildNoticeProof{Parent: "ACME-1", ParentTask: "build-child", Tree: "ACME-1", Generation: 1,
			CloseEvent: 21, CloseSeq: 2, ResultEvent: 22, ResultSeq: 3, ResultID: "3b241101-e2bb-4255-8caf-4136c566a962"},
	}
}

var closedChildResendAt = time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)

// TestACopyOfAClosedChildCheckNoticeNamesTheRowItCopies: a copy of a closed-child check notice, which
// an earlier release can have left in the outbox, keeps its proof and names the row it copies, as an
// ordinary notice's copy does, and the outbox takes it and reads it back as a closed-child check notice.
func TestACopyOfAClosedChildCheckNoticeNamesTheRowItCopies(t *testing.T) {
	t.Parallel()
	copied := closedChildResend(1, 7)
	row, err := NewOutboxRow("ACME-2", copied, closedChildResendAt)
	if err != nil {
		t.Fatalf("the outbox refuses the first copy of row 7: %v", err)
	}
	row.ID = 8
	decoded, err := DecodeOutboxPayload(row)
	if got, ok := decoded.(ClosedChildCheckNotice); err != nil || !ok || !reflect.DeepEqual(got, copied) {
		t.Fatalf("the first copy of row 7 reads back as %+v, %v; want %+v", decoded, err, copied)
	}
}

// TestAClosedChildCheckNoticeCountsNoResendWithoutTheRowItCopies: a count of copies names the row it
// counts, so a closed-child check notice that counts a copy of no row, or counts below zero, is no
// notice the outbox takes.
func TestAClosedChildCheckNoticeCountsNoResendWithoutTheRowItCopies(t *testing.T) {
	t.Parallel()
	for _, notice := range []ClosedChildCheckNotice{closedChildResend(1, 0), closedChildResend(-1, 0)} {
		if _, err := NewOutboxRow("ACME-2", notice, closedChildResendAt); err == nil {
			t.Errorf("the outbox takes a closed-child check notice counted as %d copies of row %d; want it refused", notice.Resends, notice.ResendOf)
		}
	}
}

// TestAClosedChildCheckNoticeNamesNoCopiedRowWithoutACount is the control of the two above: the
// notice as the composition offers it is taken, and one that names a copied row with no count of
// copies, or a row below one, is refused.
func TestAClosedChildCheckNoticeNamesNoCopiedRowWithoutACount(t *testing.T) {
	t.Parallel()
	if _, err := NewOutboxRow("ACME-2", closedChildResend(0, 0), closedChildResendAt); err != nil {
		t.Fatalf("the outbox refuses the closed-child check notice as the composition offers it: %v", err)
	}
	for _, notice := range []ClosedChildCheckNotice{closedChildResend(0, 7), closedChildResend(1, -1)} {
		if _, err := NewOutboxRow("ACME-2", notice, closedChildResendAt); err == nil {
			t.Errorf("the outbox takes a closed-child check notice counted as %d copies of row %d; want it refused", notice.Resends, notice.ResendOf)
		}
	}
}
