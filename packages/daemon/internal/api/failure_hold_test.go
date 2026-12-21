package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// heldByFailure uses recordtest.SeedAt to hold the issue from the given phase and hold its task.
// Failed claims do not create this hold, so tests seed it to exercise how the record answers for
// a stored failure hold.
func heldByFailure(t *testing.T, h *harness, key string, from phase.Phase) {
	t.Helper()
	seedHold(t, h, key, &record.Hold{From: from}, "for a failed claim")
}

// heldByStop holds the issue from the given phase for its owner's stop, its task stopped there
// (recordtest.SeedAt), as the owner's stop leaves it: the one hold a writer of this release takes.
func heldByStop(t *testing.T, h *harness, key string, from phase.Phase) {
	t.Helper()
	seedHold(t, h, key, &record.Hold{From: from, Reason: record.HoldTaskStopped}, "for its owner's stop")
}

// seedHold seeds key held as hold says (recordtest.SeedAt), why naming the hold in a failure.
func seedHold(t *testing.T, h *harness, key string, hold *record.Hold, why string) {
	t.Helper()
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		issue.Hold = hold
		_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.Held)
		return err
	}); err != nil {
		t.Fatalf("hold %s from %s %s: %v", key, hold.From, why, err)
	}
}
