package record

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// FoldCloseReads folds the other reads of an issue's checks into a row only while the run that
// failed that row still holds it: under a token that no longer holds it, it folds nothing and
// answers ErrOutboxLeaseLost. Under the row's own lease, an enqueue's queued-again mark included, it
// deletes every other read of the issue that no live lease holds, one that waits and one whose
// lease lapsed, and answers each with its due time and failed attempts. It leaves a read a live
// lease holds, the row itself though its own lease lapsed on the database's clock, another issue's
// read and another kind's row of the issue. The row's failed attempts rise to the greatest of the
// rows it folded, and a later fold of rows with fewer attempts lowers nothing; each fold answers
// the row's count, its own where it folds nothing.
func TestFoldCloseReadsFoldsOnlyTheWaitingReadsOfItsIssueUnderItsOwnLease(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	due := time.Now().UTC().Truncate(time.Microsecond)
	enqueue := func(issue string, payload OutboxPayload, at time.Time) int64 {
		t.Helper()
		var id int64
		inTx(t, st, func(tx pgx.Tx) {
			row, err := NewOutboxRow(issue, payload, at)
			must(t, err)
			id, err = records.EnqueueID(ctx, tx, row)
			must(t, err)
		})
		return id
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			_, err := tx.Exec(ctx, sql, args...)
			must(t, err)
		})
	}
	rowsOf := func(issue string) []int64 {
		t.Helper()
		var ids []int64
		inTx(t, st, func(tx pgx.Tx) {
			rows, err := tx.Query(ctx, "select id from outbox where issue = $1 order by id", issue)
			must(t, err)
			ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
			must(t, err)
		})
		return ids
	}
	attemptsOf := func(id int64) int {
		t.Helper()
		var attempts int
		inTx(t, st, func(tx pgx.Tx) {
			must(t, tx.QueryRow(ctx, "select attempts from outbox where id = $1", id).Scan(&attempts))
		})
		return attempts
	}
	fold := func(row OutboxRow) ([]FoldedRead, int, error) {
		t.Helper()
		var folded []FoldedRead
		var most int
		var foldErr error
		inTx(t, st, func(tx pgx.Tx) { folded, most, foldErr = records.FoldCloseReads(ctx, tx, row) })
		return folded, most, foldErr
	}

	failed := enqueue("ACME-1", CloseRead{Generation: 1}, due)
	waiting := enqueue("ACME-1", CloseRead{Generation: 1}, due.Add(time.Minute))
	lapsed := enqueue("ACME-1", CloseRead{Generation: 1}, due.Add(-time.Minute))
	running := enqueue("ACME-1", CloseRead{Generation: 1}, due)
	other := enqueue("ACME-2", CloseRead{Generation: 1}, due)
	publish := enqueue("ACME-1", CloseWaitPublish{Generation: 1}, due)
	exec("update outbox set attempts = 3, lease_token = 'this-run', lease_until = now() + interval '5 minutes' where id = $1", failed)
	exec("update outbox set attempts = 7 where id = $1", waiting)
	exec("update outbox set attempts = 12, lease_token = 'dead', lease_until = now() - interval '1 second' where id = $1", lapsed)
	exec("update outbox set lease_token = 'other-lane', lease_until = now() + interval '5 minutes' where id = $1", running)
	row := OutboxRow{ID: failed, Kind: OutboxKindCloseRead, Issue: "ACME-1", LeaseToken: "another-run"}

	if folded, _, err := fold(row); !errors.Is(err, ErrOutboxLeaseLost) || len(folded) != 0 {
		t.Fatalf("the fold under a token that does not hold row %d = %v, %v; want ErrOutboxLeaseLost and nothing folded", failed, folded, err)
	}
	if ids := rowsOf("ACME-1"); !slices.Equal(ids, []int64{failed, waiting, lapsed, running, publish}) {
		t.Fatalf("ACME-1's rows after the refused fold = %v, want all five", ids)
	}

	// Under its queued-again mark the lease is still the run's (heldUnder), and its own lease lapses
	// on the database's clock: the fold still runs, and leaves the row itself.
	exec("update outbox set lease_token = 'this-run"+queuedAgainMark+"', lease_until = now() - interval '1 second' where id = $1", failed)
	row.LeaseToken = "this-run"
	folded, most, err := fold(row)
	if err != nil {
		t.Fatalf("the fold under row %d's own lease: %v", failed, err)
	}
	slices.SortFunc(folded, func(a, b FoldedRead) int { return int(a.ID - b.ID) })
	if want := []FoldedRead{{ID: waiting, NextAt: due.Add(time.Minute), Attempts: 7}, {ID: lapsed, NextAt: due.Add(-time.Minute), Attempts: 12}}; len(folded) != len(want) ||
		folded[0].ID != want[0].ID || !folded[0].NextAt.Equal(want[0].NextAt) || folded[0].Attempts != want[0].Attempts ||
		folded[1].ID != want[1].ID || !folded[1].NextAt.Equal(want[1].NextAt) || folded[1].Attempts != want[1].Attempts {
		t.Fatalf("the fold answered %+v, want %+v: the waiting read and the read whose lease lapsed", folded, want)
	}
	if ids := rowsOf("ACME-1"); !slices.Equal(ids, []int64{failed, running, publish}) {
		t.Fatalf("ACME-1's rows after the fold = %v, want rows %d (the row itself), %d (a live lease's) and %d (another kind's)", ids, failed, running, publish)
	}
	if ids := rowsOf("ACME-2"); !slices.Equal(ids, []int64{other}) {
		t.Fatalf("ACME-2's rows after the fold = %v, want its read %d", ids, other)
	}
	if got := attemptsOf(failed); got != 12 || most != 12 {
		t.Fatalf("row %d holds %d failed attempts after the fold, and the fold answered %d; want 12 for each, the greatest of its 3 and the folded 7 and 12", failed, got, most)
	}

	fewer := enqueue("ACME-1", CloseRead{Generation: 1}, due)
	exec("update outbox set attempts = 2 where id = $1", fewer)
	if folded, most, err := fold(row); err != nil || len(folded) != 1 || folded[0].ID != fewer || most != 12 {
		t.Fatalf("the second fold = %+v, %d attempts, %v; want row %d folded and 12 attempts", folded, most, err, fewer)
	}
	if got := attemptsOf(failed); got != 12 {
		t.Fatalf("row %d holds %d failed attempts after folding a row at 2, want its 12 kept", failed, got)
	}
	if folded, most, err := fold(row); err != nil || len(folded) != 0 || most != 12 {
		t.Fatalf("a fold with nothing to fold = %+v, %d attempts, %v; want none folded and the row's own 12 attempts", folded, most, err)
	}
}

// OutboxRowsGone names each id that names no row of the outbox, a row deleted since or one never
// written, and none of a row the outbox holds, whatever its kind or lease.
func TestOutboxRowsGoneNamesTheIdsOfNoRow(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	var waiting, leased, publish, deleted int64
	inTx(t, st, func(tx pgx.Tx) {
		for _, row := range []struct {
			id      *int64
			payload OutboxPayload
		}{{&waiting, CloseRead{Generation: 1}}, {&leased, CloseRead{Generation: 1}}, {&publish, CloseWaitPublish{Generation: 1}}, {&deleted, CloseRead{Generation: 1}}} {
			outboxRow, err := NewOutboxRow("ACME-1", row.payload, time.Now())
			must(t, err)
			*row.id, err = records.EnqueueID(ctx, tx, outboxRow)
			must(t, err)
		}
		_, err := tx.Exec(ctx, "update outbox set lease_token = 'a-run', lease_until = now() + interval '5 minutes' where id = $1", leased)
		must(t, err)
		_, err = tx.Exec(ctx, "delete from outbox where id = $1", deleted)
		must(t, err)
	})
	never := deleted + 1000
	var gone []int64
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		gone, err = records.OutboxRowsGone(ctx, tx, []int64{waiting, deleted, leased, never, publish})
		must(t, err)
	})
	slices.Sort(gone)
	if !slices.Equal(gone, []int64{deleted, never}) {
		t.Fatalf("the rows gone of %d (waiting), %d (deleted), %d (leased), %d (never written) and %d (another kind) = %v, want %d and %d",
			waiting, deleted, leased, never, publish, gone, deleted, never)
	}
}
