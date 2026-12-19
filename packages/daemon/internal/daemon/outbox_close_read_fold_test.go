package daemon

import (
	"context"
	"errors"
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
// due at queuedAt. Where lapse is set, the running row's lease lapses on the database's clock
// before the result is recorded, as a read that outlasts its lease leaves it.
type closeReadFoldRig struct {
	*closeReadLeftRig
	running  int64
	queued   int64
	queuedAt time.Time
	lapse    bool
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
		if r.lapse {
			if _, err := r.pool.Exec(r.ctx, "update outbox set lease_until = now() - interval '1 second' where id = $1", r.running); err != nil {
				t.Errorf("lapse the lease of row %d: %v", r.running, err)
				return
			}
		}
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

// A read that fails folds a read of its issue due later than the backoff of their greater failed
// attempts, as a row another daemon left high on its climb during an upgrade (ledger L3): the
// folded row's due time then pulls nothing in, so the remaining row waits on that backoff, 2^9 s
// after the folded row's 9 failed attempts, where its own 3 would wait 8 s. Its fold line names the
// row's failed attempts, the folded 9 and this failure.
func TestAFoldOfAReadDueLaterWaitsOnTheGreaterClimb(t *testing.T) {
	t.Parallel()
	const climb = 512 * time.Second
	r := newCloseReadLeftRig(t, time.Now)
	r.seed(r.waiting(closeReadLeftIssue))
	failing := r.queue(closeReadLeftIssue, time.Now())
	r.set(failing, 3, time.Now())
	later := r.queue(closeReadLeftIssue, time.Now().Add(2*time.Hour))
	r.set(later, 9, time.Now().Add(2*time.Hour))
	r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
	began := time.Now().Truncate(time.Microsecond)
	r.run()
	returned := time.Now()

	if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, []int64{failing}) {
		t.Fatalf("the close_read rows after row %d's read failed = %s; want row %d alone: its failure folds row %d, which waited", failing, r.describe(rows), failing, later)
	}
	if state := rowStateOf(t, r.pool, failing); state.attempts != 10 || state.nextAt.Before(began.Add(climb)) || state.nextAt.After(returned.Add(climb)) {
		t.Fatalf("row %d after its read failed = %d attempts, due %s; want 10 attempts, the folded row's 9 and this failure, due %s after the drain, from %s to %s",
			failing, state.attempts, state.nextAt.Format(time.RFC3339Nano), climb, began.Add(climb).Format(time.RFC3339Nano), returned.Add(climb).Format(time.RFC3339Nano))
	}
	if lines := r.logged(closeReadFoldedLine, closeReadLeftIssue); len(lines) != 1 || lines[0]["folded_row"] != float64(later) || lines[0]["attempts"] != float64(10) {
		t.Fatalf("the fold lines = %v, want one naming row %d folded, with attempts 10\n%s", lines, later, r.logs.String())
	}
}

// failingFold is the record store whose fold fails, as one whose statements the database refuses.
type failingFold struct{ record.Store }

func (failingFold) FoldCloseReads(context.Context, pgx.Tx, record.OutboxRow) ([]record.FoldedRead, int, error) {
	return nil, 0, errors.New("the database refused the fold")
}

// A retry whose fold fails rolls its whole transaction back: the row whose read failed stays
// leased at the attempts it had and runs again when its lease lapses, as any retry that cannot be
// recorded does, and the row the event queued stands as the ask queued it. One line says the
// retry was not recorded.
func TestAFoldThatFailsLeavesTheRowsAsTheyWere(t *testing.T) {
	t.Parallel()
	r := newCloseReadFoldRig(t)
	r.runner.records = failingFold{r.records}
	r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
	r.run()
	r.wantQueued()

	if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, []int64{r.running, r.queued}) {
		t.Fatalf("the close_read rows after the fold failed = %s; want rows %d and %d as they were", r.describe(rows), r.running, r.queued)
	}
	if state := rowStateOf(t, r.pool, r.running); state.attempts != 12 || state.leaseToken == "" || state.leaseUntil == nil || !state.leaseUntil.After(time.Now()) {
		t.Fatalf("row %d after its retry's fold failed = %d attempts, lease %q until %v; want its 12 attempts under the run's live lease: nothing of the retry committed",
			r.running, state.attempts, state.leaseToken, state.leaseUntil)
	}
	if state := rowStateOf(t, r.pool, r.queued); state.attempts != 0 || !state.nextAt.Equal(r.queuedAt) || state.leaseToken != "" {
		t.Fatalf("row %d after the other row's fold failed = %d attempts, due %s, lease %q; want it as the ask queued it, due %s",
			r.queued, state.attempts, state.nextAt.Format(time.RFC3339Nano), state.leaseToken, r.queuedAt.Format(time.RFC3339Nano))
	}
	lines := slices.DeleteFunc(loggedMessages(t, r.logs.String(), "outbox row retry not recorded; it runs again when its lease expires"),
		func(line map[string]any) bool { return line["row"] != float64(r.running) })
	if len(lines) != 1 {
		t.Fatalf("the lines that row %d's retry was not recorded = %v, want one\n%s", r.running, lines, r.logs.String())
	}
}

// A retry that folds a read into the row whose read failed gives that row the earlier run of
// failures of the two, and forgets the folded row (closeReadStreaks.folded): a read that kept
// failing while another read answered keeps its hour at the next answer's sweep, though the row it
// now runs on began failing after that answer.
func TestAFoldKeepsTheEarlierRunOfFailures(t *testing.T) {
	t.Parallel()
	var streaks closeReadStreaks
	t0 := closeReadLeftStart
	older := record.OutboxRow{ID: 7, Kind: record.OutboxKindCloseRead, Issue: "LEGION-210"}
	newer := record.OutboxRow{ID: 8, Kind: record.OutboxKindCloseRead, Issue: "LEGION-210"}
	streaks.failed(older, t0)
	if due := streaks.answered(1, t0.Add(10*time.Second)); len(due) != 1 {
		t.Fatalf("the first answer's sweep chose %v, want row %d, failing since before it", due, older.ID)
	}
	streaks.failed(newer, t0.Add(20*time.Second))
	streaks.folded(newer, []record.FoldedRead{{ID: older.ID}})

	if _, held := streaks.failing[older.ID]; held {
		t.Fatalf("row %d is still noted as failing after its fold, want it forgotten", older.ID)
	}
	if _, chosen := streaks.chosen[older.ID]; chosen {
		t.Fatalf("row %d is still noted as chosen after its fold, want it forgotten", older.ID)
	}
	if due := streaks.answered(2, t0.Add(30*time.Second)); len(due) != 0 {
		t.Fatalf("the second answer's sweep chose %v, want none: row %d runs the read that has failed since %s, before the first answer", due, newer.ID, t0)
	}
}

// remembered answers whether the runner's memory of its failing reads (closeReadStreaks) holds row
// id.
func (r *closeReadLeftRig) remembered(id int64) bool {
	r.runner.closeReads.mu.Lock()
	defer r.runner.closeReads.mu.Unlock()
	_, failing := r.runner.closeReads.failing[id]
	return failing
}

// A read the outbox remembers as failing (closeReadStreaks) that another daemon folds into a read
// of its own, once this daemon's lease of it lapsed mid-run, is forgotten at the outbox's next
// sweep. The attempt that ends after the fold notes its failure and then finds the row gone, so no
// attempt of this daemon ends the row, and the memory would otherwise keep it until a restart.
func TestTheOutboxForgetsAFailingReadAnotherDaemonFolded(t *testing.T) {
	t.Parallel()
	r := newCloseReadLeftRig(t, time.Now)
	r.seed(r.waiting(closeReadLeftIssue))
	running := r.queue(closeReadLeftIssue, time.Now())
	r.set(running, 3, time.Now())
	r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
	var other int64
	r.duringRead = func() {
		if other != 0 {
			return
		}
		other = r.queue(closeReadLeftIssue, time.Now())
		r.lease(other, "other-daemon", "1 hour")
		if _, err := r.pool.Exec(r.ctx, "update outbox set lease_until = now() - interval '1 second' where id = $1", running); err != nil {
			t.Errorf("lapse the lease of row %d: %v", running, err)
			return
		}
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			folded, _, err := r.records.FoldCloseReads(ctx, tx, record.OutboxRow{ID: other, Kind: record.OutboxKindCloseRead, Issue: closeReadLeftIssue, LeaseToken: "other-daemon"})
			if err == nil && (len(folded) != 1 || folded[0].ID != running) {
				err = fmt.Errorf("folded %+v, want row %d", folded, running)
			}
			return err
		}); err != nil {
			t.Errorf("fold row %d into the other daemon's row %d: %v", running, other, err)
		}
	}
	r.run()
	if rows := r.readRows(closeReadLeftIssue); other == 0 || !slices.Equal(rows, []int64{other}) || !r.remembered(running) {
		t.Fatalf("after row %d's read failed, the close_read rows = %s, and the outbox remembers row %d: %v; want the other daemon's row %d alone, and row %d remembered: its attempt noted the failure",
			running, r.describe(rows), running, r.remembered(running), other, running)
	}

	r.runner.sweep(r.ctx)
	if r.remembered(running) {
		t.Fatalf("the outbox still remembers row %d after its next sweep, want it forgotten: another daemon folded it", running)
	}
}

// A read the outbox remembers as failing (closeReadStreaks) that its issue's leave drops while it
// waits to run (workflow's dropUnreadRows) is forgotten at the outbox's next sweep: nothing runs
// that row again, and the memory would otherwise keep it until a restart.
func TestTheOutboxForgetsAFailingReadItsIssuesLeaveDropped(t *testing.T) {
	t.Parallel()
	r := newCloseReadLeftRig(t, time.Now)
	r.seed(r.waiting(closeReadLeftIssue))
	failing := r.queue(closeReadLeftIssue, time.Now())
	r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
	r.run()
	if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, []int64{failing}) || !r.remembered(failing) {
		t.Fatalf("after row %d's read failed, the close_read rows = %s, and the outbox remembers it: %v; want that row waiting, remembered",
			failing, r.describe(rows), r.remembered(failing))
	}

	r.backlog(closeReadLeftIssue)
	if rows := r.readRows(closeReadLeftIssue); len(rows) != 0 {
		t.Fatalf("the close_read rows after the leave = %s, want none: nothing reads the checks of an issue out of the workflow", r.describe(rows))
	}
	r.runner.sweep(r.ctx)
	if r.remembered(failing) {
		t.Fatalf("the outbox still remembers row %d after its next sweep, want it forgotten: its issue's leave dropped it", failing)
	}
}

// An event that asks for a read while the issue's read runs past its lease keeps its read. A run
// whose lease lapsed may still be going: it may have read Dispatch before the event, and its answer
// would finish its row. So the row a run claimed does not wait however its lease stands
// (record.Store.OutboxWaiting), the ask queues a second row, and where the running read answers
// that row stands, as queued, and reads at the next drain.
func TestAnAskWhileARowRunsPastItsLeaseKeepsTheEventsRead(t *testing.T) {
	t.Parallel()
	r := newCloseReadFoldRig(t)
	r.lapse = true
	r.run()
	r.wantQueued()

	if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, []int64{r.queued}) {
		t.Fatalf("the close_read rows after row %d's read answered past its lease = %s; want row %d alone: the answered row finishes, and the read the result asked for while it ran stands",
			r.running, r.describe(rows), r.queued)
	}
	if state := rowStateOf(t, r.pool, r.queued); state.attempts != 0 || !state.nextAt.Equal(r.queuedAt) {
		t.Fatalf("row %d after the other read answered = %d attempts, due %s; want it as the ask queued it, no attempts, due %s",
			r.queued, state.attempts, state.nextAt.Format(time.RFC3339Nano), r.queuedAt.Format(time.RFC3339Nano))
	}
	r.run()
	if reads, rows := r.reads.Load(), r.readRows(closeReadLeftIssue); reads != 2 || len(rows) != 0 {
		t.Fatalf("after the next drain Dispatch was asked the results %d times and the close_read rows are %s; want two reads and no row: the event's read runs and answers",
			reads, r.describe(rows))
	}
}

// Where the read that ran past its lease fails, its retry folds the row the event's ask queued
// while it ran, as for a read under a live lease: one row is left, at its 13th failed attempt, due
// no later than the folded row, here at once.
func TestAFailedReadPastItsLeaseFoldsTheReadAskedWhileItRan(t *testing.T) {
	t.Parallel()
	r := newCloseReadFoldRig(t)
	r.lapse = true
	r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
	r.run()
	returned := time.Now()
	r.wantQueued()

	if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, []int64{r.running}) {
		t.Fatalf("the close_read rows after row %d's read failed past its lease = %s; want row %d alone: its failure folds row %d, which the result's ask queued while it ran",
			r.running, r.describe(rows), r.running, r.queued)
	}
	if state := rowStateOf(t, r.pool, r.running); state.attempts != 13 || state.nextAt.Before(r.queuedAt) || state.nextAt.After(returned) {
		t.Fatalf("row %d after its read failed = %d attempts, due %s; want 13 attempts, due from the folded row's %s to the drain's end %s",
			r.running, state.attempts, state.nextAt.Format(time.RFC3339Nano), r.queuedAt.Format(time.RFC3339Nano), returned.Format(time.RFC3339Nano))
	}
	if lines := r.logged(closeReadFoldedLine, closeReadLeftIssue); len(lines) != 1 || lines[0]["folded_row"] != float64(r.queued) {
		t.Fatalf("the fold lines = %v, want one naming row %d folded into row %d\n%s", lines, r.queued, r.running, r.logs.String())
	}
}

// A read of an issue's checks whose issue leaves the workflow while its run goes on past its lease
// is left to that run, as under a live lease: the leave drops only a row no run has claimed
// (workflow's dropUnreadRows, record.Store.OutboxWaiting), and the run, once its failed read's fact
// has committed, asks again whether anything reads the issue's checks, and finishes the row.
func TestTheCloseReadARunnerHoldsPastItsLeaseWhenItsIssueLeavesEndsWithThatAttempt(t *testing.T) {
	t.Parallel()
	r := newCloseReadLeftRig(t, time.Now)
	r.seed(r.waiting(closeReadLeftIssue))
	id := r.queue(closeReadLeftIssue, time.Now())
	r.board.resultsErr = closeReadLeftTimeout(closeReadLeftIssue)
	r.duringRead = func() {
		if _, err := r.pool.Exec(r.ctx, "update outbox set lease_until = now() - interval '1 second' where id = $1", id); err != nil {
			t.Errorf("lapse the lease of row %d: %v", id, err)
			return
		}
		r.backlog(closeReadLeftIssue)
		if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, []int64{id}) {
			t.Errorf("the close_read rows once the issue left during the read past its lease = %v, want row %d still standing: the leave drops no row a run has claimed", rows, id)
		}
	}
	r.run()

	if rows := r.readRows(closeReadLeftIssue); len(rows) != 0 {
		t.Fatalf("the close_read rows after the failed read = %s; want none: the run finishes its row, since nothing reads the checks of an issue out of the workflow", r.describe(rows))
	}
	if reads := r.reads.Load(); reads != 1 {
		t.Fatalf("Dispatch was asked the results %d times, want once: the read in flight when the issue left", reads)
	}
	if lines := r.logged("outbox close read finishes after its failed read: nothing reads its issue's checks now", closeReadLeftIssue); len(lines) != 1 {
		t.Fatalf("logged %v, want one line saying the row finished after its failed read:\n%s", lines, r.logs.String())
	}
}

// closeReadUndecodedLine is the line the outbox logs, at ERROR, as it finishes a row whose payload
// it cannot decode.
const closeReadUndecodedLine = "outbox row's payload does not decode, so the row is finished: this daemon can run no row like it"

// A read of an issue's checks whose row this daemon cannot decode, as a row a later release queued
// with a field this one does not know, is finished as refused at its run, with one line: it can
// make no read, and left to retry it would stay the issue's waiting read, fold the issue's readable
// reads into itself, and take every ask in place of a read this daemon can run. A readable row
// beside it stands as queued. The next event's ask then makes that row due, or queues one where
// there is none, and the drain reads it.
func TestAnUndecodableCloseReadIsFinishedAndTheNextAskQueuesAReadableRow(t *testing.T) {
	t.Parallel()
	for _, beside := range []bool{true, false} {
		name := "a readable row beside it"
		if !beside {
			name = "no other row"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCloseReadLeftRig(t, time.Now)
			r.seed(r.waiting(closeReadLeftIssue))
			r.merged(closeReadLeftIssue)
			var undecodable int64
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				undecodable, err = r.records.EnqueueID(ctx, tx, record.OutboxRow{Kind: record.OutboxKindCloseRead, Issue: closeReadLeftIssue,
					Payload: []byte(`{"generation":1,"later":1}`), NextAt: time.Now()})
				return err
			}); err != nil {
				t.Fatalf("queue a read of the checks with a field this release does not know: %v", err)
			}
			var readable int64
			readableAt := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
			want := []int64{}
			if beside {
				readable = r.queue(closeReadLeftIssue, readableAt)
				want = []int64{readable}
			}
			r.run()

			if rows := r.readRows(closeReadLeftIssue); !slices.Equal(rows, want) {
				t.Fatalf("the close_read rows after the drain = %s; want %s: the row that does not decode, %d, is finished, and folds nothing",
					r.describe(rows), r.describe(want), undecodable)
			}
			if beside {
				if state := rowStateOf(t, r.pool, readable); state.attempts != 0 || !state.nextAt.Equal(readableAt) {
					t.Fatalf("row %d after the drain = %d attempts, due %s; want it as queued, no attempts, due %s",
						readable, state.attempts, state.nextAt.Format(time.RFC3339Nano), readableAt.Format(time.RFC3339Nano))
				}
			}
			if lines := r.logged(closeReadUndecodedLine, closeReadLeftIssue); len(lines) != 1 || lines[0]["row"] != float64(undecodable) || lines[0]["level"] != "ERROR" {
				t.Fatalf("the lines %q = %v, want one at ERROR naming row %d\n%s", closeReadUndecodedLine, lines, undecodable, r.logs.String())
			}
			if lines := r.logged(closeReadFoldedLine, closeReadLeftIssue); len(lines) != 0 {
				t.Fatalf("the fold lines = %v, want none: a row that does not decode folds nothing", lines)
			}
			if reads := r.reads.Load(); reads != 0 {
				t.Fatalf("Dispatch was asked the results %d times, want none: the row that does not decode makes no read", reads)
			}

			asked := time.Now()
			r.apply("result-after", intake.DispatchResultChanged{Key: closeReadLeftIssue, Seq: 3, ResultID: "r1", Check: "c-after", Verdict: "pass"})
			rows := r.readRows(closeReadLeftIssue)
			if len(rows) != 1 || rows[0] == undecodable || (beside && rows[0] != readable) {
				t.Fatalf("the close_read rows after the result = %s; want one readable row: %s", r.describe(rows), map[bool]string{
					true: fmt.Sprintf("row %d, which the ask makes due", readable), false: "the row the ask queues"}[beside])
			}
			if state := rowStateOf(t, r.pool, rows[0]); state.attempts != 0 || state.nextAt.After(time.Now()) || state.nextAt.Before(asked.Add(-time.Second)) {
				t.Fatalf("row %d after the result = %d attempts, due %s; want no attempts, due at the ask, %s", rows[0], state.attempts,
					state.nextAt.Format(time.RFC3339Nano), asked.Format(time.RFC3339Nano))
			}
			r.run()
			if reads, rows := r.reads.Load(), r.readRows(closeReadLeftIssue); reads != 1 || len(rows) != 0 {
				t.Fatalf("after the next drain Dispatch was asked the results %d times and the close_read rows are %s; want one read and no row: the readable row runs and answers",
					reads, r.describe(rows))
			}
		})
	}
}
