package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func statesCaughtUp(issue record.Issue) bool {
	return issue.Phase != phase.Done && !issue.Lingers()
}

func entersStatesCatchUp(before *record.Issue, issue record.Issue, stands record.PhaseCopy) bool {
	issue.Phase = stands.Phase
	return statesCaughtUp(issue) && (before == nil || !statesCaughtUp(*before))
}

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

func (r *outbox) checkStatesRead(ctx context.Context, row record.OutboxRow) error {
	if r.readCheckStates == nil {
		return fmt.Errorf("outbox row %d: no read of check states to run for %s", row.ID, row.Issue)
	}
	return r.readCheckStates(ctx, row.Issue)
}
