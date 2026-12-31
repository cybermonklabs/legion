package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func (w *workflowRuntime) repairOpenChecks(ctx context.Context) error {
	if err := store.TransactScoped(ctx, w.pool, "repair the open production checks", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		before, known, err := store.PreviousBootRelease(ctx, tx, w.dispatchProject, w.bootRecord)
		if err != nil {
			return err
		}
		if known && w.release != "" && before == w.release {
			pg.OnCommit(ctx, func() {
				w.log.Info("the boot ran the release the project's last boot ran, so it repaired no open production check", "release", w.release)
			})
			return store.RecordBootRelease(ctx, tx, w.bootRecord, w.release)
		}
		looks, generations, err := w.engine.RepairOpenChecks(ctx, tx)
		if err != nil {
			return err
		}
		if looks != 0 || generations != 0 {
			pg.OnCommit(ctx, func() {
				w.log.Info("gave open production check looks a look id and a new task, and open checks the generation they opened at",
					"looks", looks, "generations", generations)
			})
		}
		return store.RecordBootRelease(ctx, tx, w.bootRecord, w.release)
	}); err != nil {
		return fmt.Errorf("repair the open production checks of %s: %w", w.dispatchProject, err)
	}
	return nil
}
