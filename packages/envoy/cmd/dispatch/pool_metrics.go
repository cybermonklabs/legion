package main

import (
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/metrics"
)

type metricPools struct {
	state        *startupState
	registration *processes.Registration
}

func (state *startupState) metricPools(registration *processes.Registration) metricPools {
	return metricPools{state: state, registration: registration}
}

type poolStat struct {
	name string
	stat *pgxpool.Stat
}

func registerPoolMetrics(registry *metrics.Registry, pools metricPools) {
	sample := func(read func(*pgxpool.Stat) int32) func() []metrics.GaugeSample {
		return func() []metrics.GaugeSample {
			stats := pools.stats()
			samples := make([]metrics.GaugeSample, 0, len(stats))
			for _, ps := range stats {
				samples = append(samples, metrics.GaugeSample{
					Labels: [][2]string{{"pool", ps.name}},
					Value:  int64(read(ps.stat)),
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

func (p metricPools) stats() []poolStat {
	state := p.state
	rooms, roomAppends, compaction := state.documentService.PoolStats()
	bulk, targeted := state.githubLanes.Stats()
	all := [...]poolStat{
		{"requests", state.database.Pool.Stat()},
		{"rooms", rooms},
		{"room-appends", roomAppends},
		{"health", state.health.Stat()},
		{"listen", state.listen.Stat()},
		{"leases", state.leasePool.Stat()},
		{"outbox", state.outboxPurpose.Stat()},
		{"relay", state.relayPurpose.Stat()},
		{"compaction", compaction},
		{"horizon", state.horizon.Stat()},
		{"text-trees", state.textTrees.Stat()},
		{"github-graphql-bulk", bulk},
		{"github-graphql-targeted", targeted},
		{"registry", p.registration.PoolStat()},
	}
	stats := make([]poolStat, 0, len(all))
	for _, ps := range all {
		if ps.stat != nil {
			stats = append(stats, ps)
		}
	}
	return stats
}
