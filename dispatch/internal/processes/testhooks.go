//go:build testhooks

package processes

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type instanceHooks struct {
	AfterFenceRow  func()
	AfterBeatBegin func(uint32)
}

func (h instanceHooks) afterFenceRowWritten() {
	if h.AfterFenceRow != nil {
		h.AfterFenceRow()
	}
}

func (h instanceHooks) afterBeatBegun(tx pgx.Tx) {
	if h.AfterBeatBegin != nil {
		h.AfterBeatBegin(store.ConnForTest(tx).PgConn().PID())
	}
}

// PruneForTest is one pass of RunPrune (pruneStatement), on the shared pool, or a connection or
// transaction its caller holds, and answers how many processes it pruned. A test of another package
// calls it to prune at a moment of its own beside a registration's heartbeat, in a transaction it
// holds open as a barrier where it needs one (api's fence tests of a checking build's registration).
func PruneForTest(ctx context.Context, db store.Queryer) (int64, error) {
	return prune(ctx, db)
}
