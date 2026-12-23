package record

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// A publication queued again while a run holds it — an issue's design gates (EnqueueDesignGates)
// and its role holders (store.EnqueueRoleHolders, which writes queuedAgainMark itself) — stays
// that run's to its end, and that end alone frees it. The run's renewal, the read of its lease and
// its retry still match the lease; its finish frees the row, due at once with no attempt and no
// error, rather than deleting what the change queued; and a run that no longer holds the row
// matches nothing, not even where the run that holds it now was queued again too. So no stale run
// frees, renews or retries a row another run holds.
//
// Each publication is a subtest on one database, the role holders' through store's own SQL, so the
// mark the two packages write is held to one by what record's renewal, finish and retry do over a
// row each queued again.
func TestARowQueuedAgainWhileARunHoldsItIsFreedByThatRunsEndAndNoOther(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC)
	for _, publication := range []struct {
		name  string
		issue string
		// queue queues the publication again for the change-th change of what it stands for.
		queue func(tx pgx.Tx, issue string, change int)
	}{
		{"design gates", "LEGION-301", func(tx pgx.Tx, issue string, change int) {
			must(t, records.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: issue,
				Gates: []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: fmt.Sprintf("artifact-spec-%d", change)}}}, now))
		}},
		{"role holders", "LEGION-302", func(tx pgx.Tx, issue string, _ int) {
			queued, err := store.EnqueueRoleHolders(ctx, tx, "LEGION", issue, now)
			must(t, err)
			if !queued {
				t.Fatalf("the role-holder publication of %s was refused as another project's", issue)
			}
		}},
	} {
		t.Run(publication.name, func(t *testing.T) {
			issue := publication.issue
			changes := 0
			queue := func() {
				t.Helper()
				changes++
				inTx(t, st, func(tx pgx.Tx) { publication.queue(tx, issue, changes) })
			}
			read := func() (OutboxRow, int) {
				t.Helper()
				rows, err := st.Pool().Query(ctx, `select `+outboxColumns+` from outbox where issue = $1 order by id`, issue)
				must(t, err)
				held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OutboxRow, error) { return scanOutbox(row) })
				must(t, err)
				if len(held) == 0 {
					return OutboxRow{}, 0
				}
				return held[0], len(held)
			}
			var id int64
			claim := func(at time.Time) (OutboxRow, bool) {
				t.Helper()
				var claimed OutboxRow
				var ok bool
				inTx(t, st, func(tx pgx.Tx) {
					var err error
					claimed, ok, err = records.ClaimRow(ctx, tx, id, at, time.Minute)
					must(t, err)
				})
				return claimed, ok
			}
			mustClaim := func(at time.Time, why string) OutboxRow {
				t.Helper()
				claimed, ok := claim(at)
				if !ok {
					row, _ := read()
					t.Fatalf("%s: the publication of %s was not claimable at %s: %+v", why, issue, at, row)
				}
				return claimed
			}
			claimsNothing := func(at time.Time, why string) {
				t.Helper()
				if claimed, ok := claim(at); ok {
					t.Fatalf("%s: a claim at %s took the publication of %s, leased %q: want it still the running run's", why, at, issue, claimed.LeaseToken)
				}
			}
			finish := func(lease string) error {
				t.Helper()
				var err error
				inTx(t, st, func(tx pgx.Tx) { err = records.FinishLeasedOutbox(ctx, tx, id, lease) })
				return err
			}
			retry := func(lease string, at time.Time) {
				t.Helper()
				inTx(t, st, func(tx pgx.Tx) {
					must(t, records.RetryOutbox(ctx, tx, id, lease, OutboxRetry{NextAt: at, LastError: "Dispatch is down"}))
				})
			}
			renew := func(lease string, until time.Time) (bool, bool) {
				t.Helper()
				var renewed, gone bool
				inTx(t, st, func(tx pgx.Tx) {
					var err error
					renewed, gone, err = records.RenewOutboxLease(ctx, tx, id, lease, until)
					must(t, err)
				})
				return renewed, gone
			}
			leased := func(lease string) bool {
				t.Helper()
				var held bool
				inTx(t, st, func(tx pgx.Tx) {
					var err error
					held, err = records.OutboxLeased(ctx, tx, id, lease)
					must(t, err)
				})
				return held
			}

			// The publication waits on its backoff after a failed run, with an attempt and an error.
			queue()
			queued, _ := read()
			id = queued.ID
			failed := mustClaim(now, "the first run")
			retry(failed.LeaseToken, now)

			// The next run is inside its PUT when what the row stands for changes again, and then
			// once more: the second change leaves the mark as the first wrote it, once.
			running := mustClaim(now, "the run the change lands in")
			queue()
			marked, rows := read()
			if rows != 1 || marked.ID != id || marked.LeaseToken == "" || marked.LeaseToken == running.LeaseToken {
				t.Fatalf("the publication of %s after a change in its run = %d rows, row %d leased %q: want the one row %d, its lease marked queued again (the run's own is %q)",
					issue, rows, marked.ID, marked.LeaseToken, id, running.LeaseToken)
			}
			queue()
			latest, rows := read()
			if rows != 1 || latest.LeaseToken != marked.LeaseToken {
				t.Fatalf("the publication of %s after a second change in its run = %d rows leased %q, want the one row leased %q as the first change marked it",
					issue, rows, latest.LeaseToken, marked.LeaseToken)
			}
			claimsNothing(now.Add(30*time.Second), "inside the run's lease")
			if !leased(running.LeaseToken) {
				t.Fatalf("the running run's lease of %s reads as not its own once the row was queued again", issue)
			}
			if renewed, gone := renew(running.LeaseToken, now.Add(2*time.Minute)); !renewed || gone {
				t.Fatalf("the running run's renewal of %s = renewed %t, gone %t: want its lease renewed", issue, renewed, gone)
			}
			claimsNothing(now.Add(90*time.Second), "past the lease the claim gave and inside the renewed one")

			// The run's finish frees the row, due at once, as a fresh row the change would have queued.
			if err := finish(running.LeaseToken); err != nil {
				t.Fatalf("the running run's finish of %s = %v, want the row freed", issue, err)
			}
			freed, rows := read()
			if rows != 1 || freed.ID != id || freed.LeaseToken != "" || freed.LeaseUntil != nil || freed.Attempts != 0 || freed.LastError != "" || freed.NextAt.After(now) {
				t.Fatalf("the publication of %s after the run that a change outran ended = %d rows, %+v: want the row %d unleased, with no attempt and no error, due at once",
					issue, rows, freed, id)
			}
			if string(freed.Payload) != string(latest.Payload) {
				t.Fatalf("the freed publication of %s carries %s, want what the last change queued, %s", issue, freed.Payload, latest.Payload)
			}
			next := mustClaim(now.Add(10*time.Second), "the run after the freed one")

			// The run that ended holds nothing now: its finish, its renewal, its read and its retry
			// all miss the next run's lease, and so does its finish once that run is queued again.
			if err := finish(running.LeaseToken); !errors.Is(err, ErrOutboxLeaseLost) {
				t.Fatalf("the ended run's second finish of %s = %v, want %v", issue, err, ErrOutboxLeaseLost)
			}
			if renewed, gone := renew(running.LeaseToken, now.Add(time.Hour)); renewed || gone {
				t.Fatalf("the ended run's renewal of %s = renewed %t, gone %t: want neither, the row is the next run's", issue, renewed, gone)
			}
			if leased(running.LeaseToken) {
				t.Fatalf("the ended run's lease of %s reads as its own while the next run holds the row", issue)
			}
			retry(running.LeaseToken, now.Add(time.Hour))
			if row, _ := read(); row.LeaseToken != next.LeaseToken || row.Attempts != 0 {
				t.Fatalf("the ended run's retry of %s left it leased %q with %d attempts, want the next run's %q untouched", issue, row.LeaseToken, row.Attempts, next.LeaseToken)
			}
			queue()
			if err := finish(running.LeaseToken); !errors.Is(err, ErrOutboxLeaseLost) {
				t.Fatalf("the ended run's finish of %s once the next run was queued again = %v, want %v: no run frees a row another holds", issue, err, ErrOutboxLeaseLost)
			}
			claimsNothing(now.Add(20*time.Second), "the next run, queued again, after the ended run's finish")

			// The next run fails, and the row waits its backoff as any failed run's row does.
			backoff := now.Add(5 * time.Minute)
			retry(next.LeaseToken, backoff)
			if row, rows := read(); rows != 1 || row.LeaseToken != "" || row.Attempts != 1 || !row.NextAt.Equal(backoff) || row.LastError == "" {
				t.Fatalf("the publication of %s after the queued-again run failed = %d rows, %+v: want it unleased, one attempt, due at %s", issue, rows, row, backoff)
			}

			// A run that nothing queued again finishes the row: it is deleted.
			last := mustClaim(backoff, "the run after the backoff")
			if err := finish(last.LeaseToken); err != nil {
				t.Fatalf("the last run's finish of %s = %v", issue, err)
			}
			if _, rows := read(); rows != 0 {
				t.Fatalf("the outbox holds %d publications of %s after a run nothing queued again finished, want none", rows, issue)
			}
		})
	}
}
