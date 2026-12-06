package api

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// leasedFill is what one boot fill names of its own for the loop that makes its pass, a pass the
// boot starts in the background (cmd/dispatch/main.go) and that is over for good once the fill's
// record reads done. Five functions build one, each running its fill on a given clock:
// runEmbeddingProjectKeyFillOn (the project_key labels of embeddings), runSearchItemsFillOn
// (search_items) and runRuleProjectFillOn (copied row projects) hand theirs to runLeasedFill,
// which makes the pass under the lease the fill names; runPriorityMembersFillOn (priority_members)
// and runIssueResolvedFillOn (issue_resolved) hand theirs to runUnleasedFill, leaving lease empty.
type leasedFill struct {
	// lease is the lease runLeasedFill makes the pass under; runUnleasedFill never reads it.
	lease string
	// fill makes the pass and answers how much of it its own batches did, the count the loop's
	// failure line carries: the rows it wrote for a leased fill, the issues it processed for an
	// unleased one. done reads whether the pass has recorded itself finished.
	fill func(context.Context) (int64, error)
	done func(context.Context) (bool, error)
	// retry is how long a try that did not finish the pass waits before the next, on the clock the
	// loop is given (waitThenDone): embeddingProjectKeyFillRetry and searchItemsFillRetry for the
	// leased fills, unleasedFillRetry for the unleased ones.
	retry time.Duration
	// gone is the store's sentinel for the pass's progress row not being there to read, and table
	// the table that row lives in, which the line that says so names.
	gone  error
	table string
	// waits, where set, is the store's sentinel for a pass that could not finish yet and logged
	// its own wait (store.ErrRuleProjectFleetNotOneBuild for the copied projects' fill): the loop
	// gives the lease back, writes no failure line and tries again at its retry, as for a try
	// that found the lease held.
	waits error
	// The loop's own lines: a pass that failed, a read of done that failed, and the progress row
	// gone (progressRowGone).
	failedLine, doneFailedLine, goneLine string
}

// runLeasedFill makes fill's pass under its lease, and keeps trying until the pass finishes,
// reads done, its progress row is gone, or ctx ends. Its wait between tries runs on c. The
// embeddings project_key fill, search items fill and copied row projects fill use it. A fleet
// wait of the copied projects fill releases the lease before this retry, as a failed pass does.
//
// Why it tries again rather than making one attempt. duty.Exclusive makes exactly one: a
// process that finds the lease held logs duty's own "leased pass skipped" line and is done with
// the fill for the life of that process. The embeddings project_key fill made that one attempt
// until what it costs was measured. Two processes were raced at a database of unlabelled rows:
// the loser skipped and never looked again, the winner was killed mid-pass, and three rows
// stayed unlabelled with a live process beside them that would have labelled them - until
// something booted. A project-scoped meaning search keeps the owner-joined predicate for
// exactly as long as that lasts (api/search.go, meaningProjectScope), so "until something boots"
// is the recall the slower read serves. Trying again every fill.retry bounds it: the lease is the
// session's, so a dead holder's goes back as its backend exits, and the next try takes it and
// resumes from the cursor the dead holder's committed batches left.
//
// Why the loop is written here and not taken from duty. duty.RunLeased and
// duty.RunLeasedAfterEachPass are loops that never end: they tick for the life of the process,
// which is right for a maintenance loop that has work again every interval - the sweep beside
// this one, the block index - and wrong for a pass that is over for good once the rows are
// written, since both would go on taking the lease and reading the cursor row for ever to learn
// what this process already knows. Neither takes a stop condition. Both also gate on a period
// through duty_passes (duty/exclusive.go, readPeriod), and a pass made once in the life of a
// release serves no interval, which is why the period here is zero: a lease and no period, the
// pairing the delivery consumers' bind takes for its own non-periodic work
// (delivery/held_durable.go, heldDurable.attempt). So what duty gives this loop is the gate
// (Exclusive) and the jitter (Jittered), and the stop is the one thing written here.
//
// A duty.Hold is the other primitive and is still the wrong one: a hold is for a duty one
// process must be seen to be holding and another must take over within seconds of it stopping,
// as the events outbox does, and it costs a row, a renewal every two seconds and a take-over
// path. Nothing here needs a take-over within seconds; a five-minute retry is the whole of the
// take-over this pass wants.
//
// What it logs is the fill's own lines and duty's "leased pass skipped" for each try that found
// the lease held. A failure is logged and the process serves on, for the reason
// cmd/dispatch/main.go gives, and is tried again at the next interval; a shutdown is not a
// failure, since ctx ending is how every background pass stops. The one failure it does not try
// again on is the progress row not being there to read - the row gone, or the table it lives in
// gone (progressRowGone) - which is the loop's third way out.
func runLeasedFill(ctx context.Context, c clock.Clock, leases duty.Leases, fill leasedFill) {
	for {
		finished, gone := false, false
		duty.Exclusive(ctx, nil, leases, fill.lease, time.Time{}, 0, func(ctx context.Context) {
			// The rows it had written are on the failure line: every batch before the one that
			// failed is committed and the cursor records them, so the count says how much of the
			// pass the next try has left rather than how much it lost.
			rows, err := fill.fill(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				if gone = fill.progressRowGone(err); gone {
					return
				}
				if fill.waits != nil && errors.Is(err, fill.waits) {
					return
				}
				slog.Error(fill.failedLine, "error", err, "rows", rows)
				return
			}
			finished = true
		})
		if finished || gone || ctx.Err() != nil {
			return
		}
		// The try was skipped or it failed.
		if fill.waitThenDone(ctx, c) {
			return
		}
	}
}

// waitThenDone is the tail both fill loops (runLeasedFill, runUnleasedFill) end a try that did not
// finish with: it waits fill.retry on c and then reads whether the fill is done, and answers
// whether the loop stops, which it does once ctx ends, the record reads done or the progress row is
// gone. The wait is jittered, so two processes that booted together do not try in step for the
// length of the pass. Another process may have finished the fill while this one waited, and that
// is each loop's other way out: one row read, no lease taken, and no "nothing to do" line of a pass
// that never had anything to do. A read of the record that fails is logged, and the loop tries the
// fill again.
func (fill leasedFill) waitThenDone(ctx context.Context, c clock.Clock) bool {
	if c.Sleep(ctx, duty.Jittered(fill.retry)) != nil {
		return true
	}
	done, err := fill.done(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return true
		}
		if fill.progressRowGone(err) {
			return true
		}
		slog.Error(fill.doneFailedLine, "error", err)
		return false
	}
	return done
}

// progressRowGone answers whether err is the fill's progress row not being there to read - the
// row gone, or the table it lives in gone (fill.gone, the store's sentinel for that fill:
// store.ErrEmbeddingProjectKeyProgressGone, store.ErrSearchItemsFillGone,
// store.ErrPriorityMembersProgressGone, store.ErrIssueResolvedProgressGone or
// store.ErrRuleProjectFillGone) - and writes the line that says so. Both loops call it on a failure
// of the pass, and waitThenDone, the tail both end a try with, on a failure of the
// read of done; the loop stops when it answers true. What the two absences mean is the store's to
// say, and it says it in one sentinel every read of that row answers with (store's
// progressRowGone), rather than in a SQLSTATE this package would have to match for itself.
//
// It is a reason to stop rather than to try again. Nothing in this release deletes these records:
// one migration creates each table and inserts its rows - embeddings_project_key_backfill
// (20261109120100), search_items_fill (20261201082431), priority_members_fill (20261203101734),
// issue_resolved_fill (20261205103102) and rule_project_fill (20261206171400) - and no
// statement outside the tests removes any of them. So a database without one is one somebody
// repaired by hand, one restored from a dump taken before that migration, or one somebody is in
// the middle of moving; it is not a binary newer than its database, since the boot migrates before
// it serves (cmd/dispatch/main.go). Waiting does not bring either back: the pass cannot read the
// progress row it starts from and the loop's own check cannot read its done, so both of them fail
// every time. Left to try again, the embeddings project_key fill's process logged two errors and
// took the lease every embeddingProjectKeyFillRetry for the rest of its life. It says so once and
// stops. Each reader meanwhile answers as it does before its fill finishes: a project-scoped
// meaning search by the owner each arm joins, as it does whenever the embeddings fill's row cannot
// be read (api/search.go, embeddingProjectKeysFilled); the priorities read (priorityMembersFilled)
// and the listings that read issue_resolved (issueResolvedFilled) by the walk, as each does
// whenever a read of its fill's record fails (fillRecordRead.done); and nothing in this release
// reads search_items (RunSearchItemsFill).
func (fill leasedFill) progressRowGone(err error) bool {
	if !errors.Is(err, fill.gone) {
		return false
	}
	slog.Error(fill.goneLine, "error", err, "table", fill.table)
	return true
}

// unleasedFillRetry is how long runUnleasedFill waits before trying again after a transient
// failure of its pass, jittered so processes booting together do not retry in lockstep.
const unleasedFillRetry = 30 * time.Second

// runUnleasedFill makes fill's pass with no lease, until the pass records itself done, its progress
// row is gone, or ctx ends; its wait between two tries runs on c, and fill.lease is unread. The
// fills of priority_members (RunPriorityMembersFill) and issue_resolved (RunIssueResolvedFill) make
// their passes through it.
//
// Why it takes no lease and reserves no connection of store.LeasePoolSize: a session lease exists
// to keep a second process from walking the same range for hours behind the first (as the
// embeddings and search items fills do, runLeasedFill). Here, each batch of the pass is a short
// transaction on the shared pool that acquires the advisory transaction lock the projections'
// triggers take (`priority_members_lock()`, migration 20261203101732) and locks the singleton
// cursor row for update, holding no connection between batches. Two processes running at boot
// therefore serialize batch by batch, share the remaining cursor range without repeating work, and
// both exit as soon as the record reads done.
func runUnleasedFill(ctx context.Context, c clock.Clock, fill leasedFill) {
	for {
		issues, err := fill.fill(ctx)
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		if fill.progressRowGone(err) {
			return
		}
		slog.Error(fill.failedLine, "error", err, "issues", issues)
		if fill.waitThenDone(ctx, c) {
			return
		}
	}
}

// fillRecordReread is how long a server keeps an answer that a fill has not recorded itself done
// before it reads the fill's record again (fillRecordRead.done).
const fillRecordReread = time.Second

// fillRecordRead is what a server has read of one fill's record: whether it reads done, which it
// keeps once read for the life of the process, since nothing sets a finished fill's record back;
// and the moment, on the server's clock in nanoseconds, before which it reads the record no more
// after it read it not done. The server keeps one for the fill of priority_members
// (priorityMembersFilled) and one for the fill of issue_resolved (issueResolvedFilled).
type fillRecordRead struct {
	filled   atomic.Bool
	rereadAt atomic.Int64
}

// done answers whether a read of the present may take the projection the fill writes: the request
// is of no cut, and read, the fill's record, has said done, now or before. A read at a cut keeps
// the walk, since the projection holds the present and no shadow gives it at a cut (asof). A true
// answer is kept for the life of the process, so a filled deployment pays no read of the record per
// request; a false one is read again at most once a fillRecordReread, by the first request after
// that, on c. A read of the record that fails answers false, since the walk answers right on any
// store, and logs warning unless the request has ended.
func (r *fillRecordRead) done(ctx context.Context, c clock.Clock, read func(context.Context) (bool, error), warning string) bool {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return false
	}
	if r.filled.Load() {
		return true
	}
	now := c.Now().UnixNano()
	at := r.rereadAt.Load()
	if now < at || !r.rereadAt.CompareAndSwap(at, now+int64(fillRecordReread)) {
		return false
	}
	done, err := read(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn(warning, "error", err)
		}
		return false
	}
	if done {
		r.filled.Store(true)
	}
	return done
}
