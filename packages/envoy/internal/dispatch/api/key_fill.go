package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// keyFillLease names the lease store.FillKeys runs under. Two processes of a roll must not both
// fill: each batch already reads its table's key_fills row for update, so a second process would
// only queue behind the first's batches, holding a connection for no row of its own.
const keyFillLease = "key-fill"

// keyFillRetry is how long a process waits before it tries for the lease again after a try that
// neither finished the fills nor ran at all, so a holder that dies mid-fill costs the fills one
// wait, and a process that keeps skipping pays one try and one read of key_fills each time.
const keyFillRetry = 5 * time.Minute

// RunKeyFill makes store.FillKeys' pass under keyFillLease, and keeps trying for that lease until
// every registered fill reads done in key_fills, whichever process finishes it. The boot starts it
// in the background (cmd/dispatch/startup_store_loops.go), on the goroutine and lease-pool
// reservation of the embeddings project_key fill, after that fill's loop returns. The loop is
// runLeasedFill's (api/leased_fill.go), which says why it tries again rather than once; it stops for
// good on key_fills not being there to read (store.ErrKeyFillsGone).
func RunKeyFill(ctx context.Context, database *store.Store, leases duty.Leases) {
	runLeasedFill(ctx, clock.Real(), leases, keyFillLease, fillLoop{
		fill: func(ctx context.Context) (int64, error) {
			return 0, store.FillKeys(ctx, database, slog.Default())
		},
		done:           database.KeyFillsDone,
		retry:          keyFillRetry,
		gone:           store.ErrKeyFillsGone,
		table:          "key_fills",
		failedLine:     "dispatch: the key fill failed",
		doneFailedLine: "dispatch: reading whether the key fills are finished failed",
		goneLine:       "dispatch: the key fills have no key_fills table to record their places in, so this process will not try to fill again",
	})
}
