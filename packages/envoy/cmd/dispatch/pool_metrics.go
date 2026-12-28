package main

import (
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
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
}

func collectPoolStats(pool *store.Pool, registration *processes.Registration) []store.PoolStats {
	stats := pool.Stats()
	if stat := registration.PoolStat(); stat != nil {
		stats = append(stats, store.PoolStats{Name: "registry", Stat: stat})
	}
	return stats
}
