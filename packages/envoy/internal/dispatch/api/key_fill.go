package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const keyFillLease = "key-fill"

const keyFillRetry = 5 * time.Minute

// RunKeyFill runs store.FillKeysInBackground under one lease, and tries again until every table is
// filled and the fill is not paused, after retry each time or, where that is zero, five minutes. At its start it names
// every step in key_fills, without the lease, since a server of another release can hold that for days.
func RunKeyFill(ctx context.Context, database *store.Store, leases duty.Leases, retry time.Duration) {
	runKeyFillOn(ctx, clock.Real(), database, leases, retry)
}

func runKeyFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, retry time.Duration) {
	if err := database.NameKeyFillSteps(ctx); err != nil && ctx.Err() == nil {
		slog.Error("dispatch: the steps of the key fill are not all in key_fills, so whoever watches the fill cannot see them", "error", err)
	}
	saidPaused := false
	wait := func(share float64, walBytesPerSecond int64, elapsed time.Duration, walBytes int64) time.Duration {
		saidPaused = false
		return keyFillWait(share, walBytesPerSecond, elapsed, walBytes)
	}
	search.RunLeasedFill(ctx, c, leases, keyFillLease, cmp.Or(retry, keyFillRetry), search.FillLoop{
		Fill: func(ctx context.Context) (int64, error) {
			err := database.FillKeysInBackground(ctx, slog.Default(), c, wait)
			if errors.Is(err, store.ErrKeyFillPaused) && !saidPaused {
				if errors.Is(err, store.ErrKeyFillUnwatched) {
					slog.Warn("dispatch: the key fill is paused because its watch has ended: repair or restart the program that watches it, " +
						"which moves key_fill_control.watched_until on, and the fill then goes on by itself " +
						"(\"Key fill\" in packages/envoy/internal/dispatch/store/README.md)")
				} else {
					slog.Info("dispatch: the key fill is paused; it runs once key_fill_control.paused is false")
				}
				saidPaused = true
			}
			return 0, err
		},
		Done:           database.KeyFillsDone,
		Gone:           store.ErrKeyFillsGone,
		Table:          "key_fills",
		ExpectedRetry:  store.ErrKeyFillPaused,
		FailedLine:     "dispatch: the key fill failed",
		DoneFailedLine: "dispatch: reading whether the key fill is finished failed",
		GoneLine:       "dispatch: the key fill cannot read its progress or its pause, so this process will not try to fill again",
	})
}
