package main

import (
	"log/slog"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

func registerPoolMetrics(registry *metrics.Registry, pool *store.Pool, registration *processes.Registration) {
	sample := func(read func(*pgxpool.Stat) int32) func() []metrics.GaugeSample {
		return func() []metrics.GaugeSample {
			stats := collectPoolStats(pool, registration)
			samples := make([]metrics.GaugeSample, 0, len(stats))
			for _, ps := range stats {
				samples = append(samples, metrics.GaugeSample{
					Labels: [][2]string{{"pool", ps.Name}},
					Value:  int64(read(ps.Stat)),
				})
			}
			return samples
		}
	}
	registry.NewGaugeSetFunc(
		"dispatch_db_pool_in_use_conns",
		"Connections currently acquired from each open Postgres pool.",
		sample((*pgxpool.Stat).AcquiredConns),
	)
	registry.NewGaugeSetFunc(
		"dispatch_db_pool_open_conns",
		"Total open connections (acquired, idle and being constructed) in each open Postgres pool.",
		sample((*pgxpool.Stat).TotalConns),
	)
	registry.NewGaugeSetFunc(
		"dispatch_db_pool_max_conns",
		"Configured maximum connections of each open Postgres pool.",
		sample((*pgxpool.Stat).MaxConns),
	)
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{
			Name: "dispatch_db_request_places_taken",
			Help: "Connections of each pool that requests have or that requests which have started wait for, by pool.",
		},
		{
			Name: "dispatch_db_request_places_waiting",
			Help: "New requests that wait until they are let in to each pool, by pool.",
		},
		{
			Name: "dispatch_db_request_places_limit",
			Help: "Taken places of each pool below which a new request is let in, by pool.",
		},
	}, func() [][]metrics.GaugeSample {
		taken, waiting, limit := []metrics.GaugeSample{}, []metrics.GaugeSample{}, []metrics.GaugeSample{}
		for _, ps := range pool.Stats() {
			if ps.Places == nil {
				continue
			}
			labels := [][2]string{{"pool", ps.Name}}
			taken = append(taken, metrics.GaugeSample{Labels: labels, Value: int64(ps.Places.Taken)})
			waiting = append(waiting, metrics.GaugeSample{Labels: labels, Value: int64(ps.Places.Waiting)})
			limit = append(limit, metrics.GaugeSample{Labels: labels, Value: int64(ps.Places.Size)})
		}
		return [][]metrics.GaugeSample{taken, waiting, limit}
	})
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{
			Name:    "dispatch_db_dropped_statements_total",
			Help:    "Statements whose client left while they ran, by pool and by what became of their connection: kept is the only outcome that keeps it.",
			Counter: true,
		},
		{
			Name:    "dispatch_db_foreign_cancels_total",
			Help:    "Statements that a cancel request ended while this process had sent none for their connection, by pool.",
			Counter: true,
		},
	}, func() [][]metrics.GaugeSample {
		dropped, foreign := []metrics.GaugeSample{}, []metrics.GaugeSample{}
		for _, ps := range pool.Stats() {
			if ps.Cancels == nil {
				continue
			}
			for outcome, n := range ps.Cancels.Dropped {
				dropped = append(dropped, metrics.GaugeSample{
					Labels: [][2]string{{"pool", ps.Name}, {"outcome", store.DroppedStatementOutcome(outcome).String()}},
					Value:  n,
				})
			}
			foreign = append(foreign, metrics.GaugeSample{Labels: [][2]string{{"pool", ps.Name}}, Value: ps.Cancels.Foreign})
		}
		return [][]metrics.GaugeSample{dropped, foreign}
	})
}

func registerIdleSessionMetric(registry *metrics.Registry, logger *slog.Logger) (ended func(store.EndedSession)) {
	counter := registry.NewCounter(
		"dispatch_db_idle_transaction_sessions_ended_total",
		"Postgres sessions of this process that Postgres ended because they sat idle in a transaction past their limit. The next statement on the session fails with SQLSTATE "+pgerrcode.IdleInTransactionSessionTimeout+". A line in the log names each session's pool and place. Outside the task progress worker, whose limit is half a second, a count means a frozen process, a cut link, or a limit that is too short for the work.",
	)
	counter.Declare()
	return func(session store.EndedSession) {
		counter.Inc()
		logger.Warn("dispatch: Postgres ended a session that sat idle in a transaction past its limit",
			"pool", session.Pool, "backend_pid", session.PID, "place", session.Place)
	}
}

func collectPoolStats(pool *store.Pool, registration *processes.Registration) []store.PoolStats {
	stats := pool.Stats()
	if stat := registration.PoolStat(); stat != nil {
		stats = append(stats, store.PoolStats{Name: "registry", Stat: stat})
	}
	return stats
}
