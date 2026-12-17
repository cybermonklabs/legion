package daemon

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// recoverLateCounts is the boot's pass over the late counts a stop between a launch's final-totals
// write and the count of it left waiting (workflow.(*Engine).CountStoredFinals): the triggered pass
// (CountLateFinal) runs CountStoredFinals over the whole project whenever any final of the project
// is kept, and an end that keeps a late count runs the stale drop. A count a launch that already
// ended left waiting is reached by neither unless some other final of the project later lands, so
// the boot sweeps the project once. It runs after the boot's replays, under the project barrier
// held exclusive, as every fact does, so a step end that is itself replaying either reads the final
// totals or kept its count before this reads it, and it is bounded by the boot's own budget. It
// runs through the runner (store.TransactScoped), which counts its connection in facts
// (pg.ClassFacts), as every fact's is.
func (w *workflowRuntime) recoverLateCounts(ctx context.Context, budget time.Duration) error {
	if w.engine == nil {
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	return store.TransactScoped(bounded, w.pool, "count the late finals at boot", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return w.engine.CountStoredFinals(ctx, tx)
	})
}
