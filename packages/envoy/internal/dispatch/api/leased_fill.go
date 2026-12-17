package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// fillLoop is what one boot fill names of its own for the loop that makes its pass, a pass the
// boot starts in the background (cmd/dispatch/startup_store_loops.go) and that is over for good once the fill's
// record reads done. runEmbeddingProjectKeyFillOn, runSearchItemsFillOn, runBM25CountsFillOn,
// runSearchItemsRefreshOn and runMeaningVectorsFillOn each build one and hand it to runLeasedFill
// with its lease; runUnleasedFill builds its own from a store.CursorFill and takes no lease.
type fillLoop struct {
	// fill makes the pass and answers how much of it its own batches did, the count the loop's
	// failure line carries: the rows it wrote for a leased fill, the issues it processed for an
	// unleased one. done reads whether the pass has recorded itself finished.
	fill func(context.Context) (int64, error)
	done func(context.Context) (bool, error)
	// retry is how long a try that did not finish the pass waits before the next, on the clock the
	// loop is given (waitThenDone): five minutes for the embedding and search items fills,
	// one minute for meaning vectors, and unleasedFillRetry for the unleased fills.
	retry time.Duration
	// gone is the store's sentinel for the pass's progress row, or a table or function its
	// statements use, not being there (store's progressRowGone), and table the progress table, which
	// the line that says so names as progress_table: the fill's record, not the object found missing,
	// which the line's error names.
	gone  error
	table string
	// expectedRetry is an optional sentinel for a pass that already logged why it yielded.
	// The loop retries it without also logging a failure.
	expectedRetry error
	// The loop's own lines: a pass that failed, a read of done that failed, and the progress row, or
	// a table or function the fill uses, gone (progressRowGone).
	failedLine, doneFailedLine, goneLine string
}

// runLeasedFill makes fill's pass under lease, and keeps trying for that lease until the pass
// reads done, whichever process finishes it, the progress row is gone, or ctx ends. Its wait
// between two tries runs on c. The embeddings project_key, search items, BM25 counts and meaning
// vector fills and the search items refresh make their passes through it.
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
// the lease held. A failure is logged and retried at the next interval, except an expectedRetry
// the pass already described. A shutdown is not a failure. Missing progress stops the loop
// (progressRowGone).
func runLeasedFill(ctx context.Context, c clock.Clock, leases duty.Leases, lease string, fill fillLoop) {
	for {
		finished, gone := false, false
		duty.Exclusive(ctx, nil, leases, lease, time.Time{}, 0, func(ctx context.Context) {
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
				if !errors.Is(err, fill.expectedRetry) {
					slog.Error(fill.failedLine, "error", err, "rows", rows)
				}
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
func (fill fillLoop) waitThenDone(ctx context.Context, c clock.Clock) bool {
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

// runLeasedUnlessDone reads whether fill's pass is done and, unless it is, makes it through
// runLeasedFill under lease, its wait between tries on c: a finished pass, the state of every boot
// after the one that made it, takes no lease and writes no line. A read of done that fails is
// logged and the pass is tried anyway; ctx ending or the progress row gone returns at once.
// runBM25CountsFillOn and runSearchItemsRefreshOn start their passes through it.
func (fill fillLoop) runLeasedUnlessDone(ctx context.Context, c clock.Clock, leases duty.Leases, lease string) {
	done, err := fill.done(ctx)
	if err != nil {
		if ctx.Err() != nil || fill.progressRowGone(err) {
			return
		}
		slog.Error(fill.doneFailedLine, "error", err)
	} else if done {
		return
	}
	runLeasedFill(ctx, c, leases, lease, fill)
}

// progressRowGone answers whether err carries fill.gone, the store's sentinel for that fill, and
// writes the line that says so (fill.goneLine, with the error and the fill's progress table as
// progress_table) instead of the failure's own line. Both loops call it on a failed pass, and
// waitThenDone calls it on a failed completion read; the loop stops when it answers true.
// runLeasedUnlessDone calls it too, on a failure of the read of done it makes before it tries for
// the lease, and runBM25CountsFillOn on a failure of its reopen; each returns when it answers true.
// What each absence means is the store's to say, in one sentinel, rather than in a SQLSTATE this
// package would have to match for itself. The store wraps an error in the sentinel only on the
// statements it passes through its own progressRowGone, and there it wraps the progress row gone
// (no row), any table gone (undefined_table) and any function gone (undefined_function), whichever
// object the error names. Which statements those are, and which absences a fill instead logs and
// tries again after, each sentinel's comment says (store.ErrBM25CountsFillGone,
// store.ErrMeaningVectorsFillProgressGone).
//
// It is a reason to stop rather than to try again. Nothing in this release deletes these
// records, or the tables and functions their fills use: migrations create each table and insert
// its one row -
// embeddings_project_key_backfill (20261109120100), search_items_fill (20261201082431),
// meaning_vectors_fill (20261212052520), priority_members_fill (20261203101734),
// issue_resolved_fill (20261205103102), priority_members_fields_fill (20261206010102),
// priority_members_order_fill (20261206095644), search_items_bm25_fill (20261213152844), which
// also creates the functions the BM25 counts fill calls, and search_items_refresh
// (20261217015906). No statement outside the tests removes
// them. So a database without one is one somebody repaired by hand, one restored from a dump taken
// before that migration, or one somebody is in the middle of moving; it is not a binary newer than
// its database, since the boot migrates before it serves (cmd/dispatch/startup_database.go). Waiting does not
// bring any of them back: the pass cannot read the progress row it starts from and the loop's own check
// cannot read its done, so both of them fail every time. Left to try again, the embeddings
// project_key fill's process logged two errors and took the lease every
// embeddingProjectKeyFillRetry for the rest of its life. It says so once and stops. Each reader
// meanwhile answers as it does before its fill finishes: a project-scoped meaning search by the
// owner each arm joins, as it does whenever the embeddings fill's row cannot be read
// (api/search.go, embeddingProjectKeysFilled); the priorities read by the walk
// (priorityMembersFilled), or by the fields from issues (priorityMembersFieldsFilled), a page of one
// priority's issues by the listing's text (priorityMembersOrderFilled), and the
// listings that read issue_resolved by the walk (issueResolvedFilled), as each does whenever a read
// of its fill's record fails (fillRecordRead.done); and a search of the present reads
// search_items only once it reads the search items fill's record done (searchItemsReady). No read
// takes the BM25 counts yet: a search scores each item's text.
func (fill fillLoop) progressRowGone(err error) bool {
	if !errors.Is(err, fill.gone) {
		return false
	}
	slog.Error(fill.goneLine, "error", err, "progress_table", fill.table)
	return true
}

// unleasedFillRetry is how long runUnleasedFill waits before trying again after a transient
// failure of its pass, jittered so processes booting together do not retry in lockstep.
const unleasedFillRetry = 30 * time.Second

// runUnleasedFill makes pass's pass over database with no lease, until the pass records itself
// done, its progress row is gone, or ctx ends; its wait between two tries runs on c. The fills of
// priority_members (RunPriorityMembersFill), of the fields it stores (RunPriorityMembersFieldsFill),
// of the order it stores (RunPriorityMembersOrderFill) and of issue_resolved (RunIssueResolvedFill)
// make their passes through it. Its lines name the fill
// and its progress table as store names them (pass.Name, pass.Table), and it stops on the sentinel
// store wraps a missing progress row in (pass.Gone), so no name, table or sentinel of a fill is
// written here.
//
// Why it takes no lease and reserves no connection of store.LeasePoolSize: a session lease exists
// to keep a second process from walking the same range for hours behind the first (as the
// embeddings and search items fills do, runLeasedFill). Here, each batch of the pass is a short
// transaction on the shared pool that acquires the advisory transaction lock the projections'
// triggers take (`priority_members_lock()`, migration 20261203101732) and locks the singleton
// cursor row for update, holding no connection between batches. Two processes running at boot
// therefore serialize batch by batch, share the remaining cursor range without repeating work, and
// both exit as soon as the record reads done.
func runUnleasedFill(ctx context.Context, c clock.Clock, database *store.Store, pass *store.CursorFill) {
	fill := fillLoop{
		fill:           func(ctx context.Context) (int64, error) { return pass.Run(ctx, database) },
		done:           func(ctx context.Context) (bool, error) { return pass.Done(ctx, database) },
		retry:          unleasedFillRetry,
		gone:           pass.Gone(),
		table:          pass.Table(),
		failedLine:     "dispatch: the " + pass.Name() + " fill failed",
		doneFailedLine: "dispatch: reading whether the " + pass.Name() + " fill is finished failed",
		goneLine:       "dispatch: the " + pass.Name() + " fill has no progress row to record its place in, so this process will not try to fill again",
	}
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
