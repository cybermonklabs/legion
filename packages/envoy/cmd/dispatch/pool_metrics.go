package main

import (
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// registerPoolMetrics registers the three per-pool connection gauges on registry, evaluated at
// scrape time from pool.Stats and, when registration is non-nil, the server process registry's own
// pool under the label "registry". Reading them opens no separate pool.
func registerPoolMetrics(registry *metrics.Registry, pool *store.Pool, registration *processes.Registration) {
	sample := func(read func(*pgxpool.Stat) int32) func() []metrics.GaugeSample {
		return func() []metrics.GaugeSample {
			stats := collectPoolStats(pool, registration)
			samples := make([]metrics.GaugeSample, 0, len(stats))
			for _, ps := range stats {
				if ps.Stat == nil {
					continue
				}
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
	var stats []store.PoolStats
	if pool != nil {
		stats = pool.Stats()
	}
	if stat := registration.PoolStat(); stat != nil {
		stats = append(stats, store.PoolStats{Name: "registry", Stat: stat})
	}
	return stats
}
