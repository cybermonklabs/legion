package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// repairOpenChecks is the boot's repair of the open production checks
// (workflow.Engine.RepairOpenChecks): an open look with no look id of its own gets one and a new
// task, and an open check with no generation gets the one it opened at. It runs only at a boot
// whose release differs from the release of the project's last boot, and records this boot's
// release in the same transaction (20261217084909_daemon_boot_release).
//
// The task workflow keeps it for a forward upgrade. 20261223090502_merged_into_base_rows_removed
// turns each saved wait of a done issue into a production check with look 1 open, no look id and
// no task, and leaves both to this repair. A project that upgrades from a release before that
// migration has nothing else to start such a look: no task can report it, and the check's bound
// waits while a look is open, so the check would stay open with no look running.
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
