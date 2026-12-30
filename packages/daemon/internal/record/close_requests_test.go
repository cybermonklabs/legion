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

func TestARefusedCloseSeesTheRequestQueuedBesideItAtThatMoment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	held := queueClose(t, st, CloseRequest("in_progress", "", 2), "5 minutes")
	beside := func(row OutboxRow) (bool, error) {
		var found bool
		err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "set local lock_timeout = '1s'"); err != nil {
				return err
			}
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
