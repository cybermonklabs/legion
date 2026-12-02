package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// leasedFill is one pass made once in the life of a release under a lease, in the loop
// runLeasedFill makes: what each fill that loop makes names of its own. RunEmbeddingProjectKeyFill
// and RunSearchItemsFill each build one at their call.
type leasedFill struct {
	// lease is the lease the pass runs under.
	lease string
	// fill makes the pass and answers how many rows it wrote, and done reads whether the pass has
	// recorded itself finished.
	fill func(context.Context) (int64, error)
	done func(context.Context) (bool, error)
	// retry is how long a try that neither finished the pass nor ran at all waits before the next,
	// on the clock runLeasedFill is given. The embeddings project_key fill's is a constant whose
	// test moves a fake clock to the next try (runEmbeddingProjectKeyFillOn); the search items
	// fill's is the value of its package variable when RunSearchItemsFill built this, which is why
	// its test sets that variable before it calls RunSearchItemsFill.
	retry time.Duration
	// gone is the store's sentinel for the pass's progress row not being there to read, and table
	// the table that row lives in, which the line that says so names.
	gone  error
	table string
	// The loop's own lines: a pass that failed, a read of done that failed, and the progress row
	// gone (progressRowGone).
	failedLine, doneFailedLine, goneLine string
}

// runLeasedFill makes fill's pass under its lease, and keeps trying for that lease until the pass
// reads done, whichever process finishes it, the progress row is gone, or ctx ends. Its wait
// between two tries runs on c. The embeddings project_key fill (RunEmbeddingProjectKeyFill) and
// the search items fill (RunSearchItemsFill) make their passes through it.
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
// (delivery/intake.go:660). So what duty gives this loop is the gate (Exclusive) and the jitter
// (Jittered), and the stop is the one thing written here.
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
				slog.Error(fill.failedLine, "error", err, "rows", rows)
				return
			}
			finished = true
		})
		if finished || gone || ctx.Err() != nil {
			return
		}
		// The try was skipped or it failed. Jittered, so two processes that booted together do
		// not try in step for the length of the pass.
		if c.Sleep(ctx, duty.Jittered(fill.retry)) != nil {
			return
		}
		// Another process may have finished it while this one waited, and that is this loop's
		// other way out: one row read, no lease taken, and no "nothing to do" line of a pass that
		// never had anything to do.
		done, err := fill.done(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if fill.progressRowGone(err) {
				return
			}
			slog.Error(fill.doneFailedLine, "error", err)
			continue
		}
		if done {
			return
		}
	}
}

// progressRowGone answers whether err is the fill's progress row not being there to read - the
// row gone, or the table it lives in gone (fill.gone: store.ErrEmbeddingProjectKeyProgressGone,
// store.ErrSearchItemsFillGone) - and writes the line that says so when it is, which is why it is
// called in place of each failure's own log line rather than beside it. What the two absences
// mean is the store's to say, and it says it in one sentinel every read of that row answers with,
// rather than in a SQLSTATE this package would have to match for itself.
//
// It is a reason to stop rather than to try again. Nothing in this release deletes either -
// 20261109120100 creates the table and inserts the row, and no statement removes either one -
// so a database without them is one somebody repaired by hand, one restored from a dump taken
// before that migration, or one somebody is in the middle of moving; it is not a binary newer
// than its database, since the boot migrates before it serves (cmd/dispatch/main.go). Waiting
// does not bring either back: the pass cannot read the cursor it starts from and the loop's own
// check cannot read its done, so both of them fail every time. Left to try again, this process
// logged two errors and took the lease every embeddingProjectKeyFillRetry for the rest of its
// life. It says so once and stops; a project-scoped meaning search answers by the owner each arm
// joins meanwhile, as it does whenever that row cannot be read (api/search.go,
// embeddingProjectKeysFilled). The search items fill's record (20261201082431) is the same case.
func (fill leasedFill) progressRowGone(err error) bool {
	if !errors.Is(err, fill.gone) {
		return false
	}
	slog.Error(fill.goneLine, "error", err, "table", fill.table)
	return true
}
