package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MeaningVectorsPacing bounds the fill's duty cycle and the cluster WAL produced during its work.
type MeaningVectorsPacing struct {
	Duty              float64
	WALBytesPerSecond int64
}

var DefaultMeaningVectorsPacing = MeaningVectorsPacing{Duty: 0.25, WALBytesPerSecond: 2 << 20}

const MeaningVectorsMinDuty = 0.001

func (p MeaningVectorsPacing) pause(elapsed time.Duration, walBytes int64) time.Duration {
	dutyWait := float64(elapsed) * (1/p.Duty - 1)
	walWait := float64(walBytes)/float64(p.WALBytesPerSecond)*float64(time.Second) - float64(elapsed)
	wait := max(dutyWait, walWait, 0)
	if wait >= math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(wait)
}

// RunMeaningVectorsFill fills old vectors under a lease. A paused or interrupted pass is retried.
func RunMeaningVectorsFill(ctx context.Context, database *store.Store, leases duty.Leases, pacing MeaningVectorsPacing) {
	runMeaningVectorsFillOn(ctx, clock.Real(), database, leases, pacing)
}

func runMeaningVectorsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, pacing MeaningVectorsPacing) {
	saidPaused := false
	for ctx.Err() == nil {
		finished := false
		duty.Exclusive(ctx, nil, leases, "meaning-vectors-fill", time.Time{}, 0, func(ctx context.Context) {
			var written int64
			began, lastLog := c.Now(), c.Now()
			var batches, walBytes int64
			var work time.Duration
			started := false
			for ctx.Err() == nil {
				start := c.Now()
				batch, err := database.FillMeaningVectorsBatch(ctx)
				elapsed := c.Now().Sub(start)
				work += elapsed
				if err != nil {
					if ctx.Err() == nil {
						var pgErr *pgconn.PgError
						if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
							slog.Info("dispatch: meaning vector fill yielded to a writer; retrying", "written", written)
						} else {
							slog.Error("dispatch: meaning vector fill failed", "error", err, "written", written)
						}
					}
					return
				}
				written += batch.Written
				batches++
				walBytes += batch.WALBytes
				if batch.Done {
					finished = true
					slog.Info("dispatch: meaning vector fill finished", "written", written,
						"batches", batches, "duration", c.Now().Sub(began))
					return
				}
				if batch.Paused {
					if !saidPaused {
						slog.Info("dispatch: meaning vector fill is paused; resume its progress row when ready")
						saidPaused = true
					}
					return
				}
				saidPaused = false
				if !started {
					slog.Info("dispatch: meaning vector fill began", "duty", pacing.Duty,
						"wal_bytes_per_second", pacing.WALBytesPerSecond)
					started = true
				}
				if now := c.Now(); now.Sub(lastLog) >= 30*time.Second {
					span := now.Sub(lastLog)
					slog.Info("dispatch: meaning vector fill is running", "written", written, "batches", batches,
						"wal_bytes_per_second", float64(walBytes)/span.Seconds(), "duty", work.Seconds()/span.Seconds())
					lastLog, walBytes, work = now, 0, 0
				}
				if err := c.Sleep(ctx, pacing.pause(elapsed, batch.WALBytes)); err != nil {
					return
				}
			}
		})
		if finished || c.Sleep(ctx, time.Minute) != nil {
			return
		}
	}
}
