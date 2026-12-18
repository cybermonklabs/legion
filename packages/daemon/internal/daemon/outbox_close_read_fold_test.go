package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// closeReadFoldedLine is the line a close read whose read failed logs for each read of its issue
// that waited and that its retry folded into its own row.
const closeReadFoldedLine = "outbox close read failed with another read of its issue waiting; the waiting read is folded into this row"

// closeReadFoldRig is the rig of these tests on the wall clock, since an ask finds a row leased by
// reading its lease on the database's clock (record.Store.OutboxWaiting), with one read of the
// issue's checks at 12 failed attempts, due now, whose results read applies a result recorded on
// the issue: the result asks for a read while that row runs, which queues a second row (queued),
// due at queuedAt.
type closeReadFoldRig struct {
	*closeReadLeftRig
	running  int64
	queued   int64
	queuedAt time.Time
}

func newCloseReadFoldRig(t *testing.T) *closeReadFoldRig {
	t.Helper()
	r := &closeReadFoldRig{closeReadLeftRig: newCloseReadLeftRig(t, time.Now)}
	r.seed(r.waiting(closeReadLeftIssue))
	r.merged(closeReadLeftIssue)
	r.running = r.queue(closeReadLeftIssue, time.Now())
	r.set(r.running, 12, time.Now())
	asked := false
	r.duringRead = func() {
		if asked {
			return
		}
		asked = true
		r.apply("result-during-read", intake.DispatchResultChanged{Key: closeReadLeftIssue, Seq: 3, ResultID: "r1", Check: "c-after", Verdict: "pass"})
		rows := r.readRows(closeReadLeftIssue)
		if len(rows) != 2 || rows[0] != r.running {
			t.Errorf("the close_read rows once the result was recorded during row %d's read = %s; want that row and one more: the result's ask finds the running row leased and queues a read of its own",
				r.running, r.describe(rows))
			return
		}
		r.queued, r.queuedAt = rows[1], rowStateOf(t, r.pool, rows[1]).nextAt
	}
	return r
}

// wantQueued fails the test where the result recorded during the read queued no second row.
func (r *closeReadFoldRig) wantQueued() {
	r.t.Helper()
	if r.queued == 0 {
		r.t.Fatalf("the result recorded during row %d's read queued no second read, so nothing tests the read it would fold", r.running)
	}
}

// describe is each row of ids with its failed attempts and due time, for a failure's text.
func (r *closeReadLeftRig) describe(ids []int64) string {
	r.t.Helper()
	if len(ids) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		state := rowStateOf(r.t, r.pool, id)
		parts = append(parts, fmt.Sprintf("row %d at %d attempts due %s", id, state.attempts, state.nextAt.Format(time.RFC3339Nano)))
	}
	return strings.Join(parts, ", ")
}

// lease writes row id's lease as a runner of token takes it, live until the database's now() plus
// interval, a Postgres interval such as '1 hour' or '-1 second'.
func (r *closeReadLeftRig) lease(id int64, token, interval string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, "update outbox set lease_token = $2, lease_until = now() + $3::interval where id = $1", id, token, interval); err != nil {
		r.t.Fatalf("lease outbox row %d to %s for %s: %v", id, token, interval, err)
	}
}

// A read of an issue's checks whose read fails folds the read its issue queued while it ran: an
// event that asks for a read while the row runs queues a second row, since the running read may
// have read Dispatch before the event, and the failure then takes that row over rather than leave
// it to climb its own backoff from a second beside the first. The row that failed is the one left,
// at its 13th failed attempt, so its climb goes on; it is due no later than the folded row was,
// since that row carries the event's read, and never before now: here at once. One line names the
// row folded.
func TestAFailedCloseReadFoldsTheReadQueuedWhileItRan(t *testing.T) {
	t.Parallel()
	r := newCloseReadFoldRig(t)
	r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
	r.run()
	returned := time.Now()
	r.wantQueued()

	if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, []int64{r.running}) {
		t.Fatalf("the close_read rows after row %d's read failed = %s; want row %d alone: its failure folds row %d, which the result's ask queued while it ran",
			r.running, r.describe(rows), r.running, r.queued)
	}
	if state := rowStateOf(t, r.pool, r.running); state.attempts != 13 || state.nextAt.Before(r.queuedAt) || state.nextAt.After(returned) {
		t.Fatalf("row %d after its read failed = %d attempts, due %s; want 13 attempts, due from the folded row's %s to the drain's end %s: the climb goes on, and the folded row's due time holds",
			r.running, state.attempts, state.nextAt.Format(time.RFC3339Nano), r.queuedAt.Format(time.RFC3339Nano), returned.Format(time.RFC3339Nano))
	}
	if lines := r.logged(closeReadFoldedLine, closeReadLeftIssue); len(lines) != 1 || lines[0]["row"] != float64(r.running) || lines[0]["folded_row"] != float64(r.queued) {
		t.Fatalf("the fold lines = %v, want one naming row %d folded into row %d\n%s", lines, r.queued, r.running, r.logs.String())
	}
}

// A read of an issue's checks that answers folds nothing: the row an event queued while it ran
// stands, due when the event made it due, and runs at the next drain, since the event may postdate
// the answer.
func TestAnAnsweredCloseReadLeavesTheReadQueuedWhileItRan(t *testing.T) {
	t.Parallel()
	r := newCloseReadFoldRig(t)
	r.run()
	r.wantQueued()

	if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, []int64{r.queued}) {
		t.Fatalf("the close_read rows after row %d's read answered = %s; want row %d alone: the answered row finishes, and the read the result asked for while it ran stands",
			r.running, r.describe(rows), r.queued)
	}
	if state := rowStateOf(t, r.pool, r.queued); state.attempts != 0 || !state.nextAt.Equal(r.queuedAt) {
		t.Fatalf("row %d after the other read answered = %d attempts, due %s; want it as the ask queued it, no attempts, due %s",
			r.queued, state.attempts, state.nextAt.Format(time.RFC3339Nano), r.queuedAt.Format(time.RFC3339Nano))
	}
	r.run()
	if reads, rows := r.reads.Load(), r.readRows(closeReadLeftIssue); reads != 2 || len(rows) != 0 {
		t.Fatalf("after the next drain Dispatch was asked the results %d times and the close_read rows are %s; want two reads and no row: the queued read runs and answers",
			reads, r.describe(rows))
	}
}

// The boot asks for the read of each issue whose checks it judges, and an ask that finds the
// issue's only row under a runner's lease queues a second row, as any ask does. Where the running
// read then fails, its retry folds the row the boot queued, so the issue keeps one read on the
// climb it was on.
func TestTheBootsAskWhileARowRunsLeavesOneReadAfterAFailure(t *testing.T) {
	t.Parallel()
	r := newCloseReadLeftRig(t, time.Now)
	r.seed(r.waiting(closeReadLeftIssue))
	running := r.queue(closeReadLeftIssue, time.Now())
	r.set(running, 12, time.Now())
	var claimed record.OutboxRow
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		row, ok, err := r.records.ClaimRow(ctx, tx, running, time.Now(), outboxLease)
		if err == nil && !ok {
			err = fmt.Errorf("row %d was not claimed", running)
		}
		claimed = row
		return err
	}); err != nil {
		t.Fatalf("claim the read of the checks: %v", err)
	}

	r.apply("boot", intake.DaemonBooted{Boot: 1})
	rows := r.readRows(closeReadLeftIssue)
	if len(rows) != 2 || rows[0] != running {
		t.Fatalf("the close_read rows after the boot = %s; want row %d and the row the boot's ask queued beside it", r.describe(rows), running)
	}
	queued, queuedAt := rows[1], rowStateOf(t, r.pool, rows[1]).nextAt

	r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
	err := r.runner.closeRead(r.ctx, claimed)
	if err == nil {
		t.Fatalf("row %d's read answered, want it failed", running)
	}
	r.runner.settle(r.ctx, claimed, err)
	settled := time.Now()

	if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, []int64{running}) {
		t.Fatalf("the close_read rows after row %d's read failed = %s; want row %d alone: its failure folds row %d, which the boot queued while it ran",
			running, r.describe(rows), running, queued)
	}
	if state := rowStateOf(t, r.pool, running); state.attempts != 13 || state.nextAt.Before(queuedAt) || state.nextAt.After(settled) {
		t.Fatalf("row %d after its read failed = %d attempts, due %s; want 13 attempts, due from the folded row's %s to the settle's end %s",
			running, state.attempts, state.nextAt.Format(time.RFC3339Nano), queuedAt.Format(time.RFC3339Nano), settled.Format(time.RFC3339Nano))
	}
}

// A row a crashed process left leased waits again once its lease lapses, beside the row an ask
// queued while that lease held it. The row that runs and fails folds it and keeps the greater
// climb, its 12 failed attempts and this failure; the leftover's due time, a minute past, pulls
// the retry to now, since that row may carry an event's read. One line names the row folded.
func TestAFoldAfterACrashKeepsTheClimb(t *testing.T) {
	t.Parallel()
	r := newCloseReadLeftRig(t, time.Now)
	r.seed(r.waiting(closeReadLeftIssue))
	leftover := r.queue(closeReadLeftIssue, time.Now().Add(-time.Minute))
	r.set(leftover, 12, time.Now().Add(-time.Minute))
	r.lease(leftover, "dead", "1 hour")
	fresh := r.queue(closeReadLeftIssue, time.Now())
	r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
	lapsed := false
	r.duringRead = func() {
		if lapsed {
			return
		}
		lapsed = true
		r.lease(leftover, "dead", "-1 second")
	}
	began := time.Now().Truncate(time.Microsecond)
	r.run()
	returned := time.Now()
	if !lapsed {
		t.Fatalf("no read of the results ran, want row %d's", fresh)
	}

	if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, []int64{fresh}) {
		t.Fatalf("the close_read rows after row %d's read failed = %s; want row %d alone: its failure folds row %d, whose lease lapsed during the read",
			fresh, r.describe(rows), fresh, leftover)
	}
	if state := rowStateOf(t, r.pool, fresh); state.attempts != 13 || state.nextAt.Before(began) || state.nextAt.After(returned) {
		t.Fatalf("row %d after its read failed = %d attempts, due %s; want 13 attempts, the folded row's 12 and this failure, due from the drain's start %s to its end %s",
			fresh, state.attempts, state.nextAt.Format(time.RFC3339Nano), began.Format(time.RFC3339Nano), returned.Format(time.RFC3339Nano))
	}
	if lines := r.logged(closeReadFoldedLine, closeReadLeftIssue); len(lines) != 1 || lines[0]["row"] != float64(fresh) || lines[0]["folded_row"] != float64(leftover) {
		t.Fatalf("the fold lines = %v, want one naming row %d folded into row %d\n%s", lines, leftover, fresh, r.logs.String())
	}
}
