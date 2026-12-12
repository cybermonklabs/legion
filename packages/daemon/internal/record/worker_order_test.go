package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestWorkerEventWaitsForAnEarlierFailedEvent(t *testing.T) {
	t.Parallel()
	ctx, now := context.Background(), time.Now().UTC()
	st, records := migratedStore(t), NewStore()
	var first int64
	inTx(t, st, func(tx pgx.Tx) {
		for _, kind := range []string{"launch", "end"} {
			item := WorkerEventItem{Kind: kind, Issue: "LEGION-1", Role: "implementer", Session: "s1", Model: "@default", Release: "v1", Start: "fresh"}
			row, err := NewOutboxRow("LEGION", WorkerEvent{Project: "LEGION", Run: "run-1", At: now, Events: []WorkerEventItem{item}}, now)
			must(t, err)
			id, err := records.EnqueueID(ctx, tx, row)
			must(t, err)
			if first == 0 {
				first = id
			}
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		row, ok, err := records.ClaimRow(ctx, tx, first, now, time.Minute)
		must(t, err)
		if !ok {
			t.Fatal("first event was not offered")
		}
		must(t, records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, now.Add(time.Minute), "retry", nil))
	})
	inTx(t, st, func(tx pgx.Tx) {
		due, err := records.DueRows(ctx, tx, "LEGION", "", []OutboxKind{OutboxKindWorkerEvent}, now)
		must(t, err)
		if len(due) != 0 {
			t.Fatalf("worker events due while their predecessor is delayed: %+v", due)
		}
	})
}
