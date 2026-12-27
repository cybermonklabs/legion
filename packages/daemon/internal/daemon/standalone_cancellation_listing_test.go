package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestCancelledDoneKeepsLegacyDeliveryBlockerThroughListing(t *testing.T) {
	t.Parallel()
	const (
		blocker  = "CAPTURE-2"
		closeSeq = int64(2)
	)
	for _, tc := range []struct {
		name        string
		cancelledAt int64
	}{
		{name: "ordinary_listing"},
		{name: "cancelled_listing", cancelledAt: closeSeq},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newReconcileRig(t)
			dependent := rig.listing[0]
			dependent.BlockedBy = []string{blocker}
			source := dispatch.IssueSummary{Key: blocker, Title: "Delivery blocker", ResolvedRepo: dependent.ResolvedRepo, Status: "in_progress", Rank: "B", LastSeq: 1}
			applyListing := func() {
				t.Helper()
				refused, leftOut, err := rig.w.reconcileListing(t.Context(), []dispatch.IssueSummary{source, dependent}, nil, false, nil)
				if err != nil || len(refused) != 0 || len(leftOut) != 0 {
					t.Fatalf("production listing returned refused=%v leftOut=%v err=%v", refused, leftOut, err)
				}
			}
			readBlockers := func() map[string]blockers.Row {
				t.Helper()
				rows, err := store.ReadOnly(t.Context(), rig.direct, "read stored listing blockers", func(ctx context.Context, tx pgx.Tx) (map[string]blockers.Row, error) {
					return blockers.Load(ctx, tx, rig.w.records, rig.w.dispatchProject, []string{blocker, dependent.Key})
				})
				if err != nil || len(rows) != 2 || !slices.Equal(rows[dependent.Key].Blockers, []string{blocker}) || rows[blocker].Merge != nil {
					t.Fatalf("stored legacy dependency without delivery is missing or changed: rows=%+v err=%v", rows, err)
				}
				return rows
			}
			applyListing()
			before := readBlockers()
			if before[blocker].Status != "in_progress" || before[blocker].Seq != 1 || !slices.Equal(blockers.Unfinished(before, dependent.Key), []string{blocker}) ||
				slices.Contains(tickSlotted(t, rig.direct), dependent.Key) {
				t.Fatalf("CAPACITY_NOTICE_INCOMPLETE precondition failed: %s must wait on the in-progress blocker %s without a slot, mirror=%+v", dependent.Key, blocker, before)
			}
			t.Log("CAPACITY_NOTICE_ASSERT listing-" + tc.name)

			source.Status = "done"
			source.LastSeq = closeSeq
			source.CancelledCloseSeq = tc.cancelledAt
			applyListing()
			var status string
			var seq, cancelledSeq int64
			if err := rig.direct.QueryRow(t.Context(), `select status, status_seq, cancelled_close_seq
				from dispatch_issues where key = $1`, blocker).Scan(&status, &seq, &cancelledSeq); err != nil {
				t.Fatalf("read the blocker's exact committed status and cancellation sequences: %v", err)
			}
			if status != "done" || seq != closeSeq || cancelledSeq != tc.cancelledAt {
				t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL mirror-cancellation-sequence mirror status=%s status sequence=%d cancellation sequence=%d, want done at %d with cancellation sequence %d",
					status, seq, cancelledSeq, closeSeq, tc.cancelledAt)
			}

			rows := readBlockers()
			unfinished := blockers.Unfinished(rows, dependent.Key)
			slotList := tickSlotted(t, rig.direct)
			slotted := slices.Contains(slotList, dependent.Key)
			// readBlockers fails unless both the blocker and the dependent rows are read; the slot claim is about that dependent.
			t.Logf("CAPACITY_NOTICE_SUBJECT claim=listing-dependent-slot case=%s size=%d slots=%d", tc.name, len(rows), len(slotList))
			var expected []string
			if tc.cancelledAt != 0 {
				expected = []string{blocker}
			}
			if !slices.Equal(unfinished, expected) || slotted != (len(expected) == 0) {
				t.Errorf("CAPACITY_NOTICE_PRODUCT_FAIL legacy-blocker-delivery %s after listed close of %s: slotted=%t unfinished=%v, want slotted=%t unfinished=%v",
					dependent.Key, blocker, slotted, unfinished, len(expected) == 0, expected)
			}
			t.Logf("listing blocker=%s status=%s sequence=%d cancelled_sequence=%d dependent=%s slotted=%t unfinished=%v",
				blocker, status, seq, cancelledSeq, dependent.Key, slotted, unfinished)
		})
	}
}
