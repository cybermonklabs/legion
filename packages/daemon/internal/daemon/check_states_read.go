package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// statesCaughtUp is whether the boot's catch-up of check states reads issue's log: an issue that
// is neither done nor lingering, which has a head left to test.
func statesCaughtUp(issue record.Issue) bool {
	return issue.Phase != phase.Done && !issue.Lingers()
}

// entersStatesCatchUp is whether a write of issue at stands, over before, the record it found (nil
// for none), brings the issue into the set the boot's catch-up of check states reads
// (statesCaughtUp): the write's phase is stands', never issue's own field (record.PhaseCopy).
func entersStatesCatchUp(before *record.Issue, issue record.Issue, stands record.PhaseCopy) bool {
	issue.Phase = stands.Phase
	return statesCaughtUp(issue) && (before == nil || !statesCaughtUp(*before))
}

// readCheckStatesOf reads issue's Dispatch event log on from its cursor of check states and applies
// every check.state_changed event in it, page by page, as the boot's catch-up of check states reads
// the log of an issue it reads (catchUpStatesPage): the run of a check_states_read row
// (record.CheckStatesRead), which the write that brought the issue into that set queued after the
// boot. Each applied event raises the cursor in its own transaction and each page raises it to the
// page's last sequence, so a run that fails, or a daemon that dies inside one, leaves the row to
// read on from there. The events are applied under the processed id of this boot's catch-up
// (applyCheckStateCatchUp), so an event the boot's own catch-up already applied is a duplicate
// here, which the store would keep unchanged anyway. An event the boot would leave for the next
// boot to read again is left the same way, the cursor held below it.
//
// An issue the workflow does not record, or one that is done or lingers when the row runs, is not
// read, as the boot reads none. A page Dispatch refuses, or does not answer, fails the run, and the
// outbox runs the row again on its backoff.
func (w *workflowRuntime) readCheckStatesOf(ctx context.Context, issue string) error {
	var cursor int64
	var reads bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := w.records.Issue(ctx, tx, issue)
		if err != nil || recorded == nil || !statesCaughtUp(*recorded) {
			return err
		}
		cursors, err := w.records.CheckStatesSeqs(ctx, tx, []string{issue})
		cursor, reads = cursors[issue], true
		return err
	}); err != nil || !reads {
		return err
	}
	progress := &checkStatesProgress{after: cursor, saved: cursor}
	for {
		more, err := w.catchUpStatesPage(ctx, issue, progress)
		if err != nil || !more {
			return err
		}
	}
}

// checkStatesRead runs row, a check_states_read row (record.CheckStatesRead), through the read the
// workflow runtime gives the outbox (outbox.readCheckStates).
func (r *outbox) checkStatesRead(ctx context.Context, row record.OutboxRow) error {
	if r.readCheckStates == nil {
		return fmt.Errorf("outbox row %d: no read of check states to run for %s", row.ID, row.Issue)
	}
	return r.readCheckStates(ctx, row.Issue)
}
