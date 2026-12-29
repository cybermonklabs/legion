package daemon

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func (w *workflowRuntime) recoverLateCounts(ctx context.Context, budget time.Duration) error {
	if w.engine == nil {
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	return store.TransactScoped(bounded, w.pool, "count the late finals at boot", treelock.Exclusive(), w.engine.CountStoredFinals)
}
