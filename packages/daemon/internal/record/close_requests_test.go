package record

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func queueClose(t *testing.T, st *store.Store, write StatusWrite, lease string) OutboxRow {
	t.Helper()
	row, err := NewOutboxRow("ACME-1", write, time.Now().UTC())
	must(t, err)
	inTx(t, st, func(tx pgx.Tx) {
		row.ID, err = NewStore().EnqueueID(context.Background(), tx, row)
		must(t, err)
		if lease != "" {
			_, err := tx.Exec(context.Background(), `update outbox set lease_token = 'lane', lease_until = now() + $2::interval where id = $1`, row.ID, lease)
			must(t, err)
		}
	})
	return row
}

func TestTheNewestCloseRequestTellsWhetherARunHoldsIt(t *testing.T) {
	t.Parallel()
	type queued struct {
		write StatusWrite
		lease string
	}
	first, second := CloseRequest("in_progress", "the first reason", 2), CloseRequest("in_progress", "the second reason", 2)
	for _, tc := range []struct {
		name string
		rows []queued
		want *QueuedCloseRequest
	}{
		{name: "nothing is queued"},
		{name: "a dropped request only looks", rows: []queued{{write: CloseLook("the first reason", 2), lease: "5 minutes"}}},
		{name: "the request is of another generation", rows: []queued{{write: CloseRequest("in_progress", "", 1)}}},
		{name: "the request waits", rows: []queued{{write: first}}, want: &QueuedCloseRequest{Reason: "the first reason"}},
		{name: "a run holds the request", rows: []queued{{write: first, lease: "5 minutes"}}, want: &QueuedCloseRequest{Reason: "the first reason", Held: true}},
		{name: "the lease of the run is over", rows: []queued{{write: first, lease: "-5 minutes"}}, want: &QueuedCloseRequest{Reason: "the first reason"}},
		{
			name: "a run holds a request queued before generations", want: &QueuedCloseRequest{Held: true},
			rows: []queued{{write: CloseRequest("in_progress", "", 0), lease: "5 minutes"}},
		},
		{
			name: "a second request waits beside the held one", want: &QueuedCloseRequest{Reason: "the second reason"},
			rows: []queued{{write: first, lease: "5 minutes"}, {write: second}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			for _, row := range tc.rows {
				queueClose(t, st, row.write, row.lease)
			}
			inTx(t, st, func(tx pgx.Tx) {
				got, err := NewStore().NewestCloseRequest(context.Background(), tx, "ACME-1", 2)
				must(t, err)
				if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
					t.Fatalf("the newest close request = %+v, want %+v", got, tc.want)
				}
			})
		})
	}
}

func lockingBriefly(ctx context.Context, st *store.Store, write func(context.Context, pgx.Tx) error) error {
	return store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "set local lock_timeout = '1s'"); err != nil {
			return err
		}
		return write(ctx, tx)
	})
}

func TestARefusedCloseSeesTheRequestQueuedBesideItAtThatMoment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	held := queueClose(t, st, CloseRequest("in_progress", "", 2), "5 minutes")
	beside := func(row OutboxRow) (bool, error) {
		var found bool
		err := lockingBriefly(ctx, st, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			found, err = records.CloseRequestBeside(ctx, tx, row, 2)
			return err
		})
		return found, err
	}
	queueClose(t, st, CloseLook("a dropped request's reason", 2), "")
	queueClose(t, st, CloseRequest("in_progress", "", 1), "")
	if found, err := beside(held); err != nil || found {
		t.Fatalf("beside the refused request, with a look and a request of another generation queued = %t, %v; want no request beside it", found, err)
	}

	writer, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = writer.Rollback(ctx) }()
	_, err = records.NewestCloseRequest(ctx, writer, "ACME-1", 2)
	must(t, err)
	second, err := NewOutboxRow("ACME-1", CloseRequest("in_progress", "", 2), time.Now().UTC())
	must(t, err)
	must(t, records.Enqueue(ctx, writer, second))
	found, err := beside(held)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "55P03" {
		t.Fatalf("beside the refused request while another transaction queues one = %t, %v; want it to wait for that transaction (SQLSTATE 55P03)", found, err)
	}
	must(t, writer.Commit(ctx))
	if found, err := beside(held); err != nil || !found {
		t.Fatalf("beside the refused request once the second is queued = %t, %v; want the second found", found, err)
	}
}

func TestTheEndOfACloseRequestDropsTheOneQueuedBesideItAtThatMoment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	held := queueClose(t, st, CloseRequest("in_progress", "", 2), "5 minutes")
	look := queueClose(t, st, CloseLook("a dropped request's reason", 2), "")
	older := queueClose(t, st, CloseRequest("in_progress", "", 1), "")
	drop := func(row OutboxRow) error {
		return lockingBriefly(ctx, st, func(ctx context.Context, tx pgx.Tx) error { return records.DropCloseRequestsBeside(ctx, tx, row) })
	}
	left := func() []int64 {
		rows, err := st.Pool().Query(ctx, "select id from outbox order by id")
		must(t, err)
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		must(t, err)
		return ids
	}

	writer, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = writer.Rollback(ctx) }()
	_, err = records.NewestCloseRequest(ctx, writer, "ACME-1", 2)
	must(t, err)
	second, err := NewOutboxRow("ACME-1", CloseRequest("in_progress", "", 2), time.Now().UTC())
	must(t, err)
	second.ID, err = records.EnqueueID(ctx, writer, second)
	must(t, err)
	var refused *pgconn.PgError
	if err := drop(held); !errors.As(err, &refused) || refused.Code != "55P03" {
		t.Fatalf("end the held request while another transaction queues one = %v; want it to wait for that transaction (SQLSTATE 55P03)", err)
	}
	must(t, writer.Commit(ctx))

	must(t, drop(look))
	if got, want := left(), []int64{held.ID, look.ID, older.ID, second.ID}; !slices.Equal(got, want) {
		t.Fatalf("the rows left once a row that only looks ended = %v, want %v: a request beside it is asked for in its own right", got, want)
	}
	must(t, drop(held))
	if got, want := left(), []int64{held.ID, look.ID, older.ID}; !slices.Equal(got, want) {
		t.Fatalf("the rows left once the held request ended = %v, want %v: only the request of its generation goes", got, want)
	}
}

func TestADropOfStatusRowsLocksThemInTheOrderTheyWereQueued(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	first := queueClose(t, st, CloseRequest("in_progress", "", 2), "5 minutes")
	second := queueClose(t, st, CloseRequest("in_progress", "", 2), "")
	_, err := st.Pool().Exec(ctx, "update outbox set lease_until = lease_until + interval '1 minute' where id = $1", first.ID)
	must(t, err)

	ending, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = ending.Rollback(ctx) }()
	var holder int32
	must(t, ending.QueryRow(ctx, "select pg_backend_pid() from outbox where id = $1 for update", first.ID).Scan(&holder))
	dropped := make(chan error, 1)
	go func() {
		dropped <- store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "set local enable_indexscan = off; set local enable_bitmapscan = off"); err != nil {
				return err
			}
			return records.DropStatusWrites(ctx, tx, "ACME-1")
		})
	}()
	testwait.Eventually(t, "the drop to wait for the first row", func() bool {
		var waiting bool
		must(t, st.Pool().QueryRow(ctx, "select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))", holder).Scan(&waiting))
		return waiting
	})
	if _, err := ending.Exec(ctx, "select 1 from outbox where id = $1 for update nowait", second.ID); err != nil {
		t.Fatalf("lock the second row while the drop waits for the first = %v, want it free: the end of a run locks the first row and then the second", err)
	}
	_, err = ending.Exec(ctx, "update outbox set attempts = 1, lease_token = '', lease_until = null where id = $1", first.ID)
	must(t, err)
	must(t, ending.Commit(ctx))
	must(t, testwait.Receive(t, "the drop to end", dropped))
	var left int
	must(t, st.Pool().QueryRow(ctx, "select count(*) from outbox").Scan(&left))
	if left != 0 {
		t.Fatalf("rows left after the drop = %d, want none, with the first row changed while the drop waited for it", left)
	}
}
