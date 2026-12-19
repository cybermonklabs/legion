package record_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// A lane whose lease lapsed may be slow rather than dead, and every move it has left is matched
// on the row it holds: it renews by the token alone, and finishes the row by the id and the
// token. So a start written in place of a lapsed row takes that row out from under it. Left in
// place, that lane could renew, deliver the earlier task it had already read, and then finish
// the row now carrying the later one — deleting the later task with nothing to re-place it.
func TestAStartOverALapsedOwedRowTakesItFromItsLane(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-910"
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(issue), phase.Implementing)
		must(t, records.Enqueue(ctx, tx, owedStartRow(t, issue, "Implement the change.")))
		if _, err := tx.Exec(ctx, `update outbox set lease_token = 'lane', lease_until = now() - interval '1 hour'
			where issue = $1 and kind = 'supervise'`, issue); err != nil {
			t.Fatalf("lapse the lease: %v", err)
		}
		var lapsed int64
		if err := tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue).Scan(&lapsed); err != nil {
			t.Fatalf("read the lapsed row: %v", err)
		}
		must(t, records.EnqueueStart(ctx, tx, owedStartRow(t, issue, "Implement the change again.")))
		var id int64
		var token string
		var until *time.Time
		if err := tx.QueryRow(ctx, `select id, lease_token, lease_until from outbox
			where issue = $1 and kind = 'supervise'`, issue).Scan(&id, &token, &until); err != nil {
			t.Fatalf("read the start the issue owes: %v", err)
		}
		if id == lapsed {
			t.Fatalf("the later task is on row %d, the very row the lapsed lane holds: that lane can renew its lease, deliver the earlier task and delete the later one", id)
		}
		if token != "" || until != nil {
			t.Fatalf("the start the issue owes carries lease %q until %v, want none: no lane holds a row nobody has claimed", token, until)
		}
	})
}
