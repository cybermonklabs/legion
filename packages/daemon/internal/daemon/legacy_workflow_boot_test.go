package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func (w *workflowRuntime) openUncountedRuns(ctx context.Context) error {
	if err := store.TransactScoped(ctx, w.pool, "open the uncounted runs", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		opened, err := w.engine.OpenUncountedRuns(ctx, tx)
		if err != nil {
			return err
		}
		if opened != 0 {
			pg.OnCommit(ctx, func() { w.log.Info("opened the runs a start of an earlier release began", "count", opened) })
		}
		unproved, err := w.records.UnprovedSignOffs(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		pg.OnCommit(ctx, func() { w.log.Info(unprovedSignOffsLine, "count", unproved) })
		queued, err := w.records.QueueOpenAttestations(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		if queued != 0 {
			pg.OnCommit(ctx, func() { w.log.Info("queued the attestations of open runs onto Dispatch", "count", queued) })
		}
		return nil
	}); err != nil {
		return fmt.Errorf("open the runs of %s no start of this release counted: %w", w.dispatchProject, err)
	}
	return nil
}

const unprovedSignOffsLine = "sign-offs an earlier release made that the records prove neither owed nor used; the merger's start each owes receives no sign-off mark"
