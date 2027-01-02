package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	ccsParent = "LEGION-400"
	ccsChild  = "LEGION-401"
	ccsNext   = "LEGION-402"
)

// TestTheParentKeepsItsSlotWhenItCancelsAChildWaitingInTodo: the project has one slot, and the
// parent at its own work holds it while another root waits in the line for it. The parent's child
// waits in todo with no slot and no row of its own. The managing parent's close request with a
// reason makes the child done with a cancelled close, and the daemon takes that close from Dispatch
// through the handlers of a fact. The parent still holds the slot row it held before, and the
// waiting root stays in todo with no slot.
func TestTheParentKeepsItsSlotWhenItCancelsAChildWaitingInTodo(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedStarted(t, pool, ccsParent, phase.Implementing, nil)
	held := record.Slot{Issue: ccsParent, Index: 0, AdmittedAt: fixedNow.Add(-time.Hour)}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutSlot(context.Background(), tx, held); err != nil {
			t.Fatalf("date the slot of %s: %v", ccsParent, err)
		}
	})
	seedMirror(t, pool, ccsParent, "in_progress")
	seedWaiting(t, pool, ccsNext, "B")
	seedMirror(t, pool, ccsNext, "todo")
	seedMirrorChild(t, pool, ccsChild, "todo", ccsParent)
	assertSlots(t, pool, []record.Slot{held})
	assertWaiting(t, pool, []string{ccsNext})

	cancelled := intake.DispatchIssue{Key: ccsChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed",
		Status: record.DoneStatus, Title: ccsChild, Parent: ccsParent, Rank: "C", CancelledCloseSeq: 2, StatusChanged: true}
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "child-cancelled", cancelled,
		Handlers(record.NewStore(), testProject, admission.engine, admission)...); err != nil {
		t.Fatalf("apply the cancelled close of %s: %v", ccsChild, err)
	}

	if row := cvMirrorRow(t, pool, ccsChild); row.Status != record.DoneStatus || row.CancelledCloseSeq != 2 {
		t.Fatalf("the mirror holds %+v for the child, want it done with the cancelled close at 2: the case's own premise", row)
	}
	if got := slots(t, pool); len(got) != 1 || got[0].Issue != held.Issue || got[0].Index != held.Index || !got[0].AdmittedAt.Equal(held.AdmittedAt) {
		t.Errorf("after %s cancelled %s the slots are %+v, want only the slot %s held before, %+v: the parent keeps its slot",
			ccsParent, ccsChild, got, ccsParent, held)
	}
	if next := issue(t, pool, ccsNext); next.Status != "todo" {
		t.Errorf("the root waiting in the line stands %s after %s cancelled %s, want todo: no other work takes the parent's slot",
			next.Status, ccsParent, ccsChild)
	}
}
