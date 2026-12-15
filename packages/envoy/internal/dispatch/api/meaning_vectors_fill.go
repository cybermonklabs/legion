package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MeaningVectorsPacing bounds the fill's duty cycle, the cluster WAL produced during its work, and
// the size of its first batch, which halves after each batch PostgreSQL ends at its statement bound
// (store.MeaningVectorsFillStatementBound) and is logged as the fill begins and as it halves.
type MeaningVectorsPacing struct {
	Duty              float64
	WALBytesPerSecond int64
	Batch             int
}

var DefaultMeaningVectorsPacing = MeaningVectorsPacing{Duty: 0.25, WALBytesPerSecond: 2 << 20, Batch: 200}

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
	size := pacing.Batch
	runLeasedFill(ctx, c, leases, "meaning-vectors-fill", fillLoop{
		fill: func(ctx context.Context) (int64, error) {
			var written int64
			began, lastLog := c.Now(), c.Now()
			var batches, walBytes int64
			var work time.Duration
			started := false
			for ctx.Err() == nil {
				start := c.Now()
				batch, err := database.FillMeaningVectorsBatch(ctx, size)
				elapsed := c.Now().Sub(start)
				work += elapsed
				if errors.Is(err, store.ErrMeaningVectorsFillBatchPassedBound) && size > 1 {
					size = max(size/2, 1)
					slog.Info("dispatch: meaning vector fill batch passed its bound; halving the batch", "batch", size, "error", err)
					if err := c.Sleep(ctx, pacing.pause(elapsed, 0)); err != nil {
						return written, err
					}
					continue
				}
				if err != nil {
					if errors.Is(err, store.ErrMeaningVectorsFillPaused) {
						switch {
						case !batch.Paused:
							slog.Info("dispatch: meaning vector fill yielded to a writer; retrying", "written", written)
						case !saidPaused:
							slog.Info("dispatch: meaning vector fill is paused; resume its progress row when ready")
							saidPaused = true
						}
					}
					return written, err
				}
				written += batch.Written
				batches++
				walBytes += batch.WALBytes
				if batch.Done {
					slog.Info("dispatch: meaning vector fill finished", "written", written,
						"batches", batches, "duration", c.Now().Sub(began))
					return written, nil
				}
				saidPaused = false
				if !started {
					slog.Info("dispatch: meaning vector fill began", "duty", pacing.Duty,
						"wal_bytes_per_second", pacing.WALBytesPerSecond, "batch", size)
					started = true
				}
				if now := c.Now(); now.Sub(lastLog) >= 30*time.Second {
					span := now.Sub(lastLog)
					slog.Info("dispatch: meaning vector fill is running", "written", written, "batches", batches,
						"wal_bytes_per_second", float64(walBytes)/span.Seconds(), "duty", work.Seconds()/span.Seconds())
					lastLog, walBytes, work = now, 0, 0
				}
				if err := c.Sleep(ctx, pacing.pause(elapsed, batch.WALBytes)); err != nil {
					return written, err
				}
			}
			return written, ctx.Err()
		},
		done:           database.MeaningVectorsFillDone,
		retry:          time.Minute,
		gone:           store.ErrMeaningVectorsFillProgressGone,
		table:          "meaning_vectors_fill",
		expectedRetry:  store.ErrMeaningVectorsFillPaused,
		failedLine:     "dispatch: meaning vector fill failed",
		doneFailedLine: "dispatch: reading whether the meaning vector fill is finished failed",
		goneLine:       "dispatch: the meaning vector fill cannot read its progress row, or a table or function it uses is missing, so this process will not try again",
	})
}
