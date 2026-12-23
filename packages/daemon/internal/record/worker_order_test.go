package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func TestWorkerEventWaitsForAnEarlierFailedEvent(t *testing.T) {
	t.Parallel()
	ctx, now := context.Background(), time.Now().UTC()
	st, records := migratedStore(t), NewStore()
	var first int64
	inTx(t, st, func(tx pgx.Tx) {
		for _, kind := range []string{"launch", "end"} {
			item := workerevent.Event{Kind: kind, Issue: "LEGION-1", Role: "implementer", Session: "s1", Model: "@default", Release: "v1", Start: "fresh"}
			row, err := NewOutboxRow("LEGION", WorkerEvent{Project: "LEGION", Run: "run-1", At: now, Events: []workerevent.Event{item}}, now)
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
		must(t, records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, OutboxRetry{NextAt: now.Add(time.Minute), LastError: "retry"}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		due, err := records.DueRows(ctx, tx, "LEGION", "", []OutboxKind{OutboxKindWorkerEvent}, now)
		must(t, err)
		if len(due) != 0 {
			t.Fatalf("worker events due while their predecessor is delayed: %+v", due)
		}
	})
	// The control: once the delay has passed, the delayed event is due and its successor still is
	// not, so the empty read above is the order rule's and not a read that offers no worker event.
	inTx(t, st, func(tx pgx.Tx) {
		due, err := records.DueRows(ctx, tx, "LEGION", "", []OutboxKind{OutboxKindWorkerEvent}, now.Add(2*time.Minute))
		must(t, err)
		if len(due) != 1 || due[0].ID != first {
			t.Fatalf("after the delay the due worker events are %+v, want the delayed event %d alone", due, first)
		}
	})
}

func queueWorkerOrderEvent(t *testing.T, ctx context.Context, records *Postgres, tx pgx.Tx, project, kind string, now time.Time) int64 {
	t.Helper()
	item := workerevent.Event{Kind: kind, Issue: project + "-1", Role: "implementer", Session: "s1", Model: "@default", Release: "v1", Start: "fresh"}
	row, err := NewOutboxRow(project, WorkerEvent{Project: project, Run: "run-1", At: now, Events: []workerevent.Event{item}}, now)
	must(t, err)
	id, err := records.EnqueueID(ctx, tx, row)
	must(t, err)
	return id
}

func TestWorkerEventLeaseExpiryKeepsSuccessorWaiting(t *testing.T) {
	t.Parallel()
	ctx, now := context.Background(), time.Now().UTC()
	st, records := migratedStore(t), NewStore()
	var first, second int64
	inTx(t, st, func(tx pgx.Tx) {
		first = queueWorkerOrderEvent(t, ctx, records, tx, "LEGION", "launch", now)
		second = queueWorkerOrderEvent(t, ctx, records, tx, "LEGION", "end", now)
	})
	var oldLease OutboxRow
	inTx(t, st, func(tx pgx.Tx) {
		var ok bool
		var err error
		oldLease, ok, err = records.ClaimRow(ctx, tx, first, now, time.Minute)
		must(t, err)
		if !ok {
			t.Fatal("first worker event was not claimed")
		}
	})
	expired := now.Add(time.Minute)
	var newLease OutboxRow
	inTx(t, st, func(tx pgx.Tx) {
		due, err := records.DueRows(ctx, tx, "LEGION", "", []OutboxKind{OutboxKindWorkerEvent}, expired)
		must(t, err)
		if len(due) != 1 || due[0].ID != first {
			t.Fatalf("due after lease expiry = %+v, want only first event %d", due, first)
		}
		_, ok, err := records.ClaimRow(ctx, tx, second, expired, time.Minute)
		must(t, err)
		if ok {
			t.Fatal("successor claimed while expired predecessor remains unfinished")
		}
		newLease, ok, err = records.ClaimRow(ctx, tx, first, expired, time.Minute)
		must(t, err)
		if !ok || newLease.LeaseToken == oldLease.LeaseToken {
			t.Fatal("expired predecessor was not reclaimed under a new lease")
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		err := records.FinishLeasedOutbox(ctx, tx, first, oldLease.LeaseToken)
		if !errors.Is(err, ErrOutboxLeaseLost) {
			t.Fatalf("finish under stale lease = %v, want ErrOutboxLeaseLost", err)
		}
		must(t, records.FinishLeasedOutbox(ctx, tx, first, newLease.LeaseToken))
	})
	inTx(t, st, func(tx pgx.Tx) {
		due, err := records.DueRows(ctx, tx, "LEGION", "", []OutboxKind{OutboxKindWorkerEvent}, expired)
		must(t, err)
		if len(due) != 1 || due[0].ID != second {
			t.Fatalf("due after predecessor finishes = %+v, want successor %d", due, second)
		}
	})
}

func TestWorkerEventConcurrentTransactionsUseInsertionOrderAfterBothCommit(t *testing.T) {
	t.Parallel()
	ctx, now := context.Background(), time.Now().UTC()
	st, records := migratedStore(t), NewStore()
	earlier, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer earlier.Rollback(ctx)
	first := queueWorkerOrderEvent(t, ctx, records, earlier, "LEGION", "launch", now)
	var second int64
	inTx(t, st, func(tx pgx.Tx) {
		second = queueWorkerOrderEvent(t, ctx, records, tx, "LEGION", "end", now)
	})
	if second <= first {
		t.Fatalf("fixture ids = %d, %d; want insertion order", first, second)
	}
	must(t, earlier.Commit(ctx))
	inTx(t, st, func(tx pgx.Tx) {
		due, err := records.DueRows(ctx, tx, "LEGION", "", []OutboxKind{OutboxKindWorkerEvent}, now)
		must(t, err)
		if len(due) != 1 || due[0].ID != first {
			t.Fatalf("due after reverse-order commits = %+v, want first inserted event %d", due, first)
		}
		_, ok, err := records.ClaimRow(ctx, tx, second, now, time.Minute)
		must(t, err)
		if ok {
			t.Fatal("later inserted event claimed before its predecessor finished")
		}
	})
}

func TestWorkerEventOrderingIsIsolatedByProject(t *testing.T) {
	t.Parallel()
	ctx, now := context.Background(), time.Now().UTC()
	st, records := migratedStore(t), NewStore()
	var legionFirst, otherFirst, otherSecond int64
	inTx(t, st, func(tx pgx.Tx) {
		legionFirst = queueWorkerOrderEvent(t, ctx, records, tx, "LEGION", "launch", now)
		otherFirst = queueWorkerOrderEvent(t, ctx, records, tx, "OTHER", "launch", now)
		otherSecond = queueWorkerOrderEvent(t, ctx, records, tx, "OTHER", "end", now)
	})
	inTx(t, st, func(tx pgx.Tx) {
		row, ok, err := records.ClaimRow(ctx, tx, legionFirst, now, time.Minute)
		must(t, err)
		if !ok {
			t.Fatal("LEGION event was not claimed")
		}
		must(t, records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, OutboxRetry{NextAt: now.Add(time.Minute), LastError: "retry"}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		due, err := records.DueRows(ctx, tx, "LEGION", "", []OutboxKind{OutboxKindWorkerEvent}, now)
		must(t, err)
		if len(due) != 0 {
			t.Fatalf("LEGION list = %+v, want none: LEGION's one event waits for its retry, and OTHER's are another project's", due)
		}
		due, err = records.DueRows(ctx, tx, "OTHER", "", []OutboxKind{OutboxKindWorkerEvent}, now)
		must(t, err)
		if len(due) != 1 || due[0].ID != otherFirst {
			t.Fatalf("OTHER list = %+v, want only its first event %d", due, otherFirst)
		}
		_, ok, err := records.ClaimRow(ctx, tx, otherSecond, now, time.Minute)
		must(t, err)
		if ok {
			t.Fatal("OTHER successor claimed before its own predecessor finished")
		}
		_, ok, err = records.ClaimRow(ctx, tx, otherFirst, now, time.Minute)
		must(t, err)
		if !ok {
			t.Fatal("OTHER's first event was not claimed while LEGION's event waits for its retry")
		}
	})
}
