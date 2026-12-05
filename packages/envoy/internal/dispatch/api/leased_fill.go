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
// runLeasedFill makes: what each fill that loop makes names of its own. Each fill's function that
// runs it on a given clock builds one (runSearchItemsFillOn).
type leasedFill struct {
	// lease is the lease the pass runs under.
	lease string
	// fill makes the pass and answers how many rows it wrote, and done reads whether the pass has
	// recorded itself finished.
	fill func(context.Context) (int64, error)
	done func(context.Context) (bool, error)
	// retry is how long a try that neither finished the pass nor ran at all waits before the next,
	// on the clock runLeasedFill is given.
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
// between two tries runs on c. The search items fill (RunSearchItemsFill) uses it.
//
// duty.Exclusive makes one attempt: a process that finds the lease held logs duty's own
// "leased pass skipped" line. Trying again every fill.retry means that if the holder dies
// mid-pass, another process can resume from its committed cursor without a restart.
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
// row gone, or the table it lives in gone (fill.gone). It logs the absence instead of the
// caller's ordinary error. The store maps both cases to one sentinel so this code does not
// need to match SQLSTATE.
//
// Neither the pass nor its completion check can run without the progress row. The search items
// migration (20261201082431) creates both table and row, and no statement removes either, so
// waiting will not bring them back.
func (fill leasedFill) progressRowGone(err error) bool {
	if !errors.Is(err, fill.gone) {
		return false
	}
	slog.Error(fill.goneLine, "error", err, "table", fill.table)
	return true
}
