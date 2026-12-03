package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// TestLateUnsentStatusWithoutStore settles nothing when the runner has no store.
func TestLateUnsentStatusWithoutStore(t *testing.T) {
	t.Parallel()
	runner := outbox{}
	if err := runner.settleMoved(t.Context(), record.OutboxRow{}, record.StatusWrite{}, errLateStatusWrite); err != nil {
		t.Fatalf("settling a late row without a store: %v", err)
	}
}

// TestLateUnsentStatusTakesBackItsCountWithoutRestoringTheEntry checks both send fences.
// Dispatch shows another status, but the late row still owns the counted status.
// Settling does not send the write or restore the entry it was queued at.
func TestLateUnsentStatusTakesBackItsCountWithoutRestoringTheEntry(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before-read", "after-read"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-840"
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			seedRecord(t, pool, record.Issue{
				Key: key, Status: "in_progress", DispatchStatus: "testing", LastDispatchSeq: 100, SeenSeq: 100,
			})
			var wantFence record.Fence
			putEntry := func(entry int64) error {
				return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := records.PutPhase(ctx, tx, record.PhaseRow{
						Issue: key, Role: claim.RolePlanner, Entry: entry, EntryRaisedAt: time.Now().UTC(),
					}); err != nil {
						return err
					}
					var err error
					wantFence, err = record.ReadFence(ctx, tx, records, key, false)
					return err
				})
			}
			if err := putEntry(1); err != nil {
				t.Fatal(err)
			}
			write := record.OrdinaryStatusWrite("in_progress", "testing", "")
			write.TracksCount = true
			var queued record.OutboxRow
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				queued, err = record.NewFencedRow(ctx, tx, records, key, write, time.Now())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			row := leasedOutboxRow(t, pool, records, queued)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.SetStatusOwner(ctx, tx, key, row.ID, false)
			}); err != nil {
				t.Fatal(err)
			}
			board := &outboxDispatch{issue: dispatch.Issue{Key: key, Status: "testing", LastSeq: 100}}
			runner := &outbox{pool: pool, records: records, dispatch: board, log: quietLogger(),
				now: time.Now, handlers: []intake.Handler{keptEngine(records)}}
			advanced := false
			advance := func() {
				t.Helper()
				if err := putEntry(2); err != nil {
					t.Fatal(err)
				}
				advanced = true
			}
			if when == "before-read" {
				advance()
			} else {
				runner.statusRowRead = func(context.Context, record.OutboxRow, int64) {
					advance()
				}
			}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("finish the late status row: %v", err)
			}
			if !advanced {
				t.Fatal("test did not advance the phase entry")
			}
			got := recordOf(t, pool, records, key)
			if len(board.statuses) != 0 || got.Status != board.issue.Status || got.StatusOwner != 0 {
				t.Fatalf("invariant 1: writes=%v, record=%s owner=%d, Dispatch=%s", board.statuses, got.Status, got.StatusOwner, board.issue.Status)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				fence, err := record.ReadFence(ctx, tx, records, key, false)
				if err == nil && (fence != wantFence || got.Phase != phase.Planning) {
					t.Errorf("settling a late status changed the run: phase=%s fence=%+v", got.Phase, fence)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
