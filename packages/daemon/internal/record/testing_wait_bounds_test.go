package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The workflow core's pending bounds are read from the outbox (PendingTestingWaitBounds): the wait
// of every testing_wait_bound row of the issue, in row order, leaving out a row whose bound the
// daemon has applied, which it marks processed under the outbox source by the row's own event id
// (TestingWaitBoundEventID), while the row itself stays until its finish. A row of another issue, a
// row of another kind carrying the same wait, and an event of that id under another source change
// nothing.
func TestThePendingTestingWaitBoundsAreTheIssuesUnappliedRowsInRowOrder(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	completed := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	wait := func(record string, serial int64) TestingWait {
		return TestingWait{Task: "default", Entry: 1, CompletedAt: completed, Record: record, Serial: serial, Tested: "c3",
			Repo: "acme/widgets", Number: 7}
	}
	first, second, third := wait("test-1", 1), wait("test-2", 2), wait("test-3", 3)
	enqueue := func(tx pgx.Tx, issue string, payload OutboxPayload) int64 {
		t.Helper()
		row, err := NewOutboxRow(issue, payload, completed.Add(10*time.Minute))
		must(t, err)
		id, err := records.EnqueueID(ctx, tx, row)
		must(t, err)
		return id
	}
	pending := func() []TestingWait {
		t.Helper()
		var got []TestingWait
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			got, err = records.PendingTestingWaitBounds(ctx, tx, "ACME-1")
			must(t, err)
		})
		return got
	}

	var ids []int64
	inTx(t, st, func(tx pgx.Tx) {
		ids = append(ids, enqueue(tx, "ACME-1", TestingWaitBound{TestingWait: first}))
		enqueue(tx, "ACME-1", TestingHeadRead{TestingWait: wait("test-read", 9)})
		enqueue(tx, "ACME-2", TestingWaitBound{TestingWait: wait("test-other", 8)})
		ids = append(ids, enqueue(tx, "ACME-1", TestingWaitBound{TestingWait: second}))
		ids = append(ids, enqueue(tx, "ACME-1", TestingWaitBound{TestingWait: third}))
	})
	if got, want := pending(), []TestingWait{first, second, third}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the pending bounds of ACME-1 = %+v, want its three testing_wait_bound rows in row order %+v", got, want)
	}

	inTx(t, st, func(tx pgx.Tx) {
		_, err := records.MarkProcessed(ctx, tx, "outbox", TestingWaitBoundEventID("ACME-1", ids[1]))
		must(t, err)
		_, err = records.MarkProcessed(ctx, tx, "dispatch", TestingWaitBoundEventID("ACME-1", ids[2]))
		must(t, err)
	})
	if got, want := pending(), []TestingWait{first, third}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the pending bounds of ACME-1 after the outbox applied the second row's bound = %+v, want %+v: "+
			"the applied row left out, and the third kept, whose id only another source processed", got, want)
	}
	var left int
	inTx(t, st, func(tx pgx.Tx) {
		must(t, tx.QueryRow(ctx, `select count(*) from outbox where issue = 'ACME-1' and kind = $1`, string(OutboxKindTestingWaitBound)).Scan(&left))
	})
	if left != 3 {
		t.Fatalf("ACME-1's testing_wait_bound rows = %d, want all three still queued: the read leaves out the applied one by its event, not its finish", left)
	}
}
