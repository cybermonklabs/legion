package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestOutboxWaitingCountsOnlyARowNoLiveLeaseHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	waiting := func(issue string, kind OutboxKind) (OutboxRow, bool) {
		t.Helper()
		var row OutboxRow
		var got bool
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			row, got, err = records.OutboxWaiting(ctx, tx, issue, kind)
			must(t, err)
		})
		return row, got
	}
	lease := func(until string) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			tag, err := tx.Exec(ctx, `update outbox set lease_token = 'lane', lease_until = now() + $1::interval
				where issue = 'ACME-1' and kind = $2`, until, string(OutboxKindCloseRead))
			must(t, err)
			if tag.RowsAffected() != 1 {
				t.Fatalf("leased %d close_read rows of ACME-1, want the one", tag.RowsAffected())
			}
		})
	}
	if _, got := waiting("ACME-1", OutboxKindCloseRead); got {
		t.Fatal("a close_read row of ACME-1 waits with the outbox empty")
	}

	due := time.Now().UTC().Truncate(time.Microsecond)
	inTx(t, st, func(tx pgx.Tx) {
		row, err := NewOutboxRow("ACME-1", CloseRead{Generation: 1}, due)
		must(t, err)
		must(t, records.Enqueue(ctx, tx, row))
	})
	for _, tc := range []struct {
		issue string
		kind  OutboxKind
		want  bool
	}{
		{"ACME-1", OutboxKindCloseRead, true},
		{"ACME-1", OutboxKindCloseWaitPublish, false},
		{"ACME-2", OutboxKindCloseRead, false},
	} {
		if _, got := waiting(tc.issue, tc.kind); got != tc.want {
			t.Errorf("a %s row of %s with one close_read of ACME-1 queued and unleased waits = %t, want %t", tc.kind, tc.issue, got, tc.want)
		}
	}
	if row, _ := waiting("ACME-1", OutboxKindCloseRead); row.ID == 0 || row.Issue != "ACME-1" ||
		row.Kind != OutboxKindCloseRead || !row.NextAt.Equal(due) {
		t.Errorf("the waiting row answered = %+v, want the close_read row of ACME-1 queued for %s, with its id", row, due)
	}

	lease("5 minutes")
	if _, got := waiting("ACME-1", OutboxKindCloseRead); got {
		t.Error("the close_read row of ACME-1 a lane runs now under a live lease waits, want it not waiting: the fact its run applies could never queue the next read")
	}
	lease("-5 minutes")
	if _, got := waiting("ACME-1", OutboxKindCloseRead); !got {
		t.Error("the close_read row of ACME-1 whose lease lapsed does not wait, want it waiting: its lane runs it again from the start")
	}
}

func TestARowOutboxWaitingAnswersIsClaimedOnlyOnceItsWriterEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	due := time.Now().UTC().Truncate(time.Microsecond)
	inTx(t, st, func(tx pgx.Tx) {
		row, err := NewOutboxRow("ACME-1", CloseWaitPublish{Generation: 1}, due)
		must(t, err)
		must(t, records.Enqueue(ctx, tx, row))
	})
	writer, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = writer.Rollback(ctx) }()
	waiting, found, err := records.OutboxWaiting(ctx, writer, "ACME-1", OutboxKindCloseWaitPublish)
	must(t, err)
	if !found {
		t.Fatal("the close_wait_publish row of ACME-1, queued and unleased, does not wait")
	}
	claimHeldBy(t, st, waiting.ID, "the writer that found it waiting")
	must(t, writer.Commit(ctx))
	if claimed, err := claimRow(st, waiting.ID); err != nil || !claimed {
		t.Fatalf("a lane's claim of row %d once its writer committed = claimed %t, error %v; want it claimed", waiting.ID, claimed, err)
	}
}

func TestAStackedCarryReadFoundWaitingIsClaimedOnlyOnceItsWriterEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	read := StackedCarryRead{Repo: "acme/widgets", Branch: "legion/ACME-1", Base: "legion/ACME-0.b",
		After: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), Commit: "merge-43", Number: 45, Head: "head-45"}
	var id int64
	inTx(t, st, func(tx pgx.Tx) {
		row, err := NewOutboxRow("ACME-1", read, time.Now().UTC())
		must(t, err)
		id, err = records.EnqueueID(ctx, tx, row)
		must(t, err)
	})
	writer, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = writer.Rollback(ctx) }()
	other := read
	other.Head = "head-47"
	if found, err := records.StackedCarryReadWaiting(ctx, writer, "ACME-1", other); err != nil || found {
		t.Fatalf("a read of another head waits = %t, %v; want none", found, err)
	}
	if found, err := records.StackedCarryReadWaiting(ctx, writer, "ACME-1", read); err != nil || !found {
		t.Fatalf("the queued, unleased read of ACME-1 waits = %t, %v; want it found", found, err)
	}
	claimHeldBy(t, st, id, "the writer that found it waiting")
	must(t, writer.Commit(ctx))
	if claimed, err := claimRow(st, id); err != nil || !claimed {
		t.Fatalf("a lane's claim of row %d once its writer committed = claimed %t, error %v; want it claimed", id, claimed, err)
	}
}

func claimRow(st *store.Store, id int64) (bool, error) {
	var claimed bool
	err := store.Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "set local lock_timeout = '1s'"); err != nil {
			return err
		}
		var err error
		_, claimed, err = NewStore().ClaimRow(ctx, tx, id, time.Now().UTC(), time.Minute)
		return err
	})
	return claimed, err
}

func claimHeldBy(t *testing.T, st *store.Store, id int64, holder string) {
	t.Helper()
	claimed, err := claimRow(st, id)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "55P03" {
		t.Fatalf("a lane's claim of row %d while %s is open = claimed %t, error %v; want it to wait for the row's lock until the timeout (SQLSTATE 55P03): a claim before that writer commits runs the row on the record before its change",
			id, holder, claimed, err)
	}
}
