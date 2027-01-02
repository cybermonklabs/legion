package sessionlog

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Spend returns committed spend for the given UTC calendar day, or the database's current UTC day if day is zero.
func (l *PG) Spend(ctx context.Context, key string, day time.Time) (float64, error) {
	var usd float64
	var at *time.Time
	if !day.IsZero() {
		at = &day
	}
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select coalesce((select usd from budget_spend
			where key = $1 and day = (coalesce($2::timestamptz, clock_timestamp()) at time zone 'UTC')::date), 0)::float8`, key, at)).Scan(&usd)
	})
	return usd, err
}

// ReservePace returns the delay measured on the database clock. An upsert locks the
// deployment's row across drivers, including the race to create its first reservation.
func (l *PG) ReservePace(ctx context.Context, host, model string, seconds float64) (time.Duration, error) {
	var delay float64
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Write(`insert into model_pace (host, model, tat)
			values ($1, $2, clock_timestamp() + $3 * interval '1 second')
			on conflict (host, model) do update set tat = greatest(model_pace.tat, clock_timestamp()) + $3 * interval '1 second'
			returning greatest(0, extract(epoch from tat - clock_timestamp())::float8 - 60)`, host, model, seconds)).Scan(&delay)
	})
	return time.Duration(delay * float64(time.Second)), err
}

// SettlePace corrects the estimate without resetting debt from other drivers.
func (l *PG) SettlePace(ctx context.Context, host, model string, seconds float64) error {
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`update model_pace set tat = tat + $3 * interval '1 second'
			where host = $1 and model = $2`, host, model, seconds))
		return err
	})
}

type WaitNotice struct {
	Turn   int       `json:"turn"`
	Until  time.Time `json:"until"`
	Reason string    `json:"reason"`
}

// NotifyWait is best effort live traffic, not part of the session's replay.
func (l *PG) NotifyWait(ctx context.Context, sid uuid.UUID, epoch int64, wait WaitNotice) error {
	payload, err := json.Marshal(Notice{Session: sid, Wait: &wait})
	if err != nil {
		return err
	}
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`select pg_notify($3, $4) from sessions
			where id = $1 and (`+fence("$2", "clock_timestamp()")+`)`, sid, epoch, Channel, string(payload)))
		return err
	})
}

// CheckModelLease prevents a wait from releasing another provider call after takeover.
func (l *PG) CheckModelLease(ctx context.Context, sid uuid.UUID, epoch int64) error {
	var live bool
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select exists(select from sessions
			where id = $1 and (`+fence("$2", "clock_timestamp()")+`))`, sid, epoch)).Scan(&live)
	})
	if err == nil && !live {
		return ErrFenced
	}
	return err
}
