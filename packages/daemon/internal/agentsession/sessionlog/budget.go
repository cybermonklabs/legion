package sessionlog

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Spend is the USD that budget key's sessions spent on model calls on day's UTC date, or on
// today's by the database's clock when day is zero. A driver's model_reply, checkpoint or
// compaction_failed charges its usage's cost to its session's budget key in the insert that
// commits it (migration model_pace_budget_spend), so a write the lease fence refuses charges
// nothing.
func (l *PG) Spend(ctx context.Context, key string, day time.Time) (float64, error) {
	var on *time.Time
	if !day.IsZero() {
		utc := day.UTC()
		on = &utc
	}
	var usd float64
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select coalesce(sum(usd), 0)::float8 from budget_spend
			where key = $1 and day = coalesce(($2::timestamptz at time zone 'UTC')::date,
				(clock_timestamp() at time zone 'UTC')::date)`, key, on)).Scan(&usd)
	})
	if err != nil {
		return 0, fmt.Errorf("sessionlog: spend of budget key %q: %w", key, err)
	}
	return usd, nil
}

// Pace takes cost from the token quota of model at host (harness.model_quotas) by the generic cell
// rate algorithm: the quota's theoretical arrival time moves cost past the later of itself and the
// database's clock, and a request may go once that time is within a minute of the clock. It answers
// how long the request must wait, 0 when it may go at once. Every driver on the log shares the
// quota, since each reads and moves the same row.
func (l *PG) Pace(ctx context.Context, host, model string, cost time.Duration) (time.Duration, error) {
	var wait int64
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Write(`insert into model_pace (host, model, tat)
			values ($1, $2, clock_timestamp() + $3 * interval '1 microsecond')
			on conflict (host, model) do update
				set tat = greatest(model_pace.tat, clock_timestamp()) + $3 * interval '1 microsecond'
			returning greatest(0, floor(extract(epoch from tat - interval '1 minute' - clock_timestamp()) * 1000000))::bigint`,
			host, model, cost.Microseconds())).Scan(&wait)
	})
	if err != nil {
		return 0, fmt.Errorf("sessionlog: pace %s at %s: %w", model, host, err)
	}
	return time.Duration(wait) * time.Microsecond, nil
}

// Repace moves the quota's theoretical arrival time by delta: back when a request took fewer
// tokens than it reserved, or never went, and forward when it took more.
func (l *PG) Repace(ctx context.Context, host, model string, delta time.Duration) error {
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`update model_pace set tat = tat + $3 * interval '1 microsecond'
			where host = $1 and model = $2`, host, model, delta.Microseconds()))
		return err
	})
	if err != nil {
		return fmt.Errorf("sessionlog: repace %s at %s: %w", model, host, err)
	}
	return nil
}
