package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// If this test fails because it is brittle, delete it.
func TestAHolderThatKeepsItsSlotThroughAWaitIsMarkedWhenTheWaitBegan(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := ruledAdmission(t, 2, record.MainRule, silent())
	seedSlottedInPhase(t, pool, acmeProject, "ACME-1", "a", phase.Implementing, nil)
	seedSlottedInPhase(t, pool, acmeProject, "ACME-2", "b", phase.Implementing, nil)
	seedMirrorIn(t, pool, acmeProject, "ACME-1", "in_progress", "ACME-9")
	seedMirrorIn(t, pool, acmeProject, "ACME-9", "in_progress")
	seedMirrorIn(t, pool, acmeProject, "ACME-2", "in_progress")

	waitsSince := func() map[string]*time.Time {
		t.Helper()
		marks := map[string]*time.Time{}
		for _, slot := range slots(t, pool) {
			marks[slot.Issue] = slot.WaitsSince
		}
		return marks
	}
	began := fixedNow
	tickThrough(t, pool, admission, "tick-1")
	if marks := waitsSince(); len(marks) != 2 || marks["ACME-1"] == nil || !marks["ACME-1"].Equal(began) || marks["ACME-2"] != nil {
		t.Fatalf("after the first pass the slots' waits read %v, want ACME-1 waiting since %s and ACME-2 waiting on nothing", marks, began)
	}

	admission.now = func() time.Time { return fixedNow.Add(time.Hour) }
	tickThrough(t, pool, admission, "tick-2")
	if marks := waitsSince(); marks["ACME-1"] == nil || !marks["ACME-1"].Equal(began) {
		t.Fatalf("a later pass left ACME-1's wait %v, want the moment it began, %s", marks["ACME-1"], began)
	}

	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: "ACME-1",
			Project: acmeProject, Seq: 2, Unmet: record.Carry([]string{})}); err != nil {
			t.Fatalf("report ACME-1's blockers met on the mirror: %v", err)
		}
	})
	tickThrough(t, pool, admission, "tick-3")
	if marks := waitsSince(); len(marks) != 2 || marks["ACME-1"] != nil {
		t.Fatalf("after Dispatch reported its blockers met the slots' waits read %v, want ACME-1 waiting on nothing", marks)
	}
}
