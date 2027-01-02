package enroll

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
)

type ServingClock struct {
	Enrollments               *Service
	Interval, NotServingAfter time.Duration
	OnReplicas                func(replicas int)
	Clock                     clock.Clock

	processOnce sync.Once
	process     string
}

const servingLock int64 = 8330019

const servingPrune = time.Hour

func (c *ServingClock) Run(ctx context.Context) {
	timers := c.timers()
	due := timers.Now().Add(c.Interval)
	tick := timers.NewTimer(c.Interval)
	defer tick.Stop()
	failing := false
	for {
		err := c.Beat(ctx)
		switch {
		case ctx.Err() != nil:
		case err != nil && !failing:
			slog.Warn("broker: the serving clock could not beat; it retries every interval and logs again once it beats",
				"process", c.processID(), "error", err, "timed_out", beatTimedOut(err))
			failing = true
		case err == nil && failing:
			slog.Info("broker: the serving clock beats again")
			failing = false
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C():
		}
		received := timers.Now()
		next := due.Add(c.Interval)
		for !next.After(received) {
			next = next.Add(c.Interval)
		}
		due = next
		tick.Reset(due.Sub(received))
	}
}

func beatTimedOut(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "57014")
}

func (c *ServingClock) processID() string {
	c.processOnce.Do(func() { c.process = uuid.NewString() })
	return c.process
}

func (c *ServingClock) timers() clock.Clock {
	if c.Clock == nil {
		return clock.Real()
	}
	return c.Clock
}

func (c *ServingClock) Beat(ctx context.Context) error {
	ctx, cancel := c.timers().WithTimeout(ctx, c.Interval)
	defer cancel()
	process := c.processID()
	pool, err := c.Enrollments.Store.ForBeats()
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	bound := strconv.FormatInt(max(c.Interval.Milliseconds(), 1), 10) + "ms"
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true), set_config('statement_timeout', $1, true),
		set_config('idle_in_transaction_session_timeout', $1, true)`, bound); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `with beat as (select clock_timestamp() at)
		insert into broker_serving (process, last_serving_at, not_serving_after)
		select $1, beat.at, $2::interval from beat
		where broker_outage_since(beat.at) is null
		on conflict (process) do update set
			last_serving_at = greatest(broker_serving.last_serving_at, excluded.last_serving_at),
			not_serving_after = excluded.not_serving_after`, process, c.NotServingAfter)
	if err != nil {
		return err
	}
	var gaveBack bool
	var gap time.Duration
	var last time.Time
	var restored int64
	if tag.RowsAffected() == 0 {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, servingLock); err != nil {
			return err
		}
		var at time.Time
		var outageSince *time.Time
		if err := tx.QueryRow(ctx, `select beat.at, broker_outage_since(beat.at)
			from (select clock_timestamp() at) beat`).Scan(&at, &outageSince); err != nil {
			return err
		}
		gaveBack = outageSince != nil
		if gaveBack {
			last = *outageSince
			gap = at.Sub(last)
			tag, err := tx.Exec(ctx, `update enrollments set lease_expires_at = least(lease_expires_at + $1::interval, $2::timestamptz + $3::interval)
				where revoked_at is null and lease_expires_at > $4::timestamptz`, gap, at, c.Enrollments.Lease, last)
			if err != nil {
				return err
			}
			restored = tag.RowsAffected()
		}
		if _, err := tx.Exec(ctx, `insert into broker_serving (process, last_serving_at, not_serving_after) values ($1, $2, $3::interval)
			on conflict (process) do update set
				last_serving_at = greatest(broker_serving.last_serving_at, excluded.last_serving_at),
				not_serving_after = excluded.not_serving_after`, process, at, c.NotServingAfter); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `delete from broker_serving where process in (
			select process from broker_serving
			where last_serving_at < (select max(last_serving_at) from broker_serving) - $1::interval
			for update skip locked)`, servingPrune); err != nil {
		return err
	}
	var replicas int
	if err := tx.QueryRow(ctx, `select count(*) from broker_serving where clock_timestamp() - last_serving_at <= not_serving_after`).Scan(&replicas); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if gaveBack {
		slog.Info("broker: gave back the time no broker was serving to every lease still running when the last broker served",
			"gap", gap, "last_serving_at", last, "enrollments", restored)
	}
	if c.OnReplicas != nil {
		c.OnReplicas(replicas)
	}
	return nil
}
