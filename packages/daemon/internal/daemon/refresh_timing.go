package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// refreshTimingLine is the temporary line each read of the live records writes (refreshLive): the
// admission-pass load rig reads the refresher's share of the fact lock from it, which the intake
// stage sample does not cover, since the refresher applies no fact. It goes with that sample.
const refreshTimingLine = "daemon: live records refresh timing (temporary)"

// timedLiveRefresh is serializedTx for the read of the live records, timed: it writes one
// refreshTimingLine per read that took the fact lock, with the wait for the lock (lock_wait, from
// the read's start to the lock taken, every retry of the transaction included), the read itself
// (read) and the time the lock was held to the transaction's end (held), each a Go duration, and
// whether the read failed.
func timedLiveRefresh(ctx context.Context, pool *store.Pool, log *slog.Logger, write func(ctx context.Context, tx pgx.Tx) error) error {
	began := time.Now()
	var locked, read time.Time
	err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return fmt.Errorf("serialize the read of the live records with admission: %w", err)
		}
		locked = time.Now()
		err := write(ctx, tx)
		read = time.Now()
		return err
	})
	if !locked.IsZero() {
		log.Info(refreshTimingLine, "lock_wait", locked.Sub(began), "read", read.Sub(locked), "held", time.Since(locked), "failed", err != nil)
	}
	return err
}
