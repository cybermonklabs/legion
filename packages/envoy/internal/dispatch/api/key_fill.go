package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const keyFillLease = "key-fill"

const keyFillRetry = 5 * time.Minute

// RunKeyFill runs store.FillKeys under one lease, and tries again until every table is filled.
func RunKeyFill(ctx context.Context, database *store.Store, leases duty.Leases) {
	runKeyFillOn(ctx, clock.Real(), database, leases)
}

func runKeyFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases) {
	runLeasedFill(ctx, c, leases, keyFillLease, fillLoop{
		fill:           func(ctx context.Context) (int64, error) { return 0, database.FillKeys(ctx, slog.Default()) },
		done:           database.KeyFillsDone,
		retry:          keyFillRetry,
		gone:           store.ErrKeyFillsGone,
		table:          "key_fills",
		failedLine:     "dispatch: the key fill failed",
		doneFailedLine: "dispatch: reading whether the key fill is finished failed",
		goneLine:       "dispatch: the key fill has no progress table to record its place in, so this process will not try to fill again",
	})
}
