package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const keyFillLease = "key-fill"

const keyFillRetry = 5 * time.Minute

var DefaultKeyFillPacing = FillPacing{Duty: 0.25, WALBytesPerSecond: 2 << 20}

// RunKeyFill runs store.FillKeysInBackground at pacing under one lease, and tries again until every table is
// filled, every constraint on the filled keys is validated and the fill is not paused.
func RunKeyFill(ctx context.Context, database *store.Store, leases duty.Leases, pacing FillPacing) {
	runKeyFillOn(ctx, clock.Real(), database, leases, pacing)
}

func runKeyFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, pacing FillPacing) {
	saidPaused := false
	wait := func(elapsed time.Duration, walBytes int64) time.Duration {
		saidPaused = false
		return pacing.pause(elapsed, walBytes)
	}
	runLeasedFill(ctx, c, leases, keyFillLease, fillLoop{
		fill: func(ctx context.Context) (int64, error) {
			err := database.FillKeysInBackground(ctx, slog.Default(), c, wait)
			if errors.Is(err, store.ErrKeyFillPaused) && !saidPaused {
				slog.Info("dispatch: the key fill is paused; it runs once key_fill_control.paused is false")
				saidPaused = true
			}
			return 0, err
		},
		done:           database.KeysHeld,
		retry:          keyFillRetry,
		gone:           store.ErrKeyFillsGone,
		table:          "key_fills",
		expectedRetry:  store.ErrKeyFillPaused,
		failedLine:     "dispatch: the key fill failed",
		doneFailedLine: "dispatch: reading whether the key fill is finished failed",
		goneLine:       "dispatch: the key fill cannot read its progress or its pause, so this process will not try to fill again",
	})
}
