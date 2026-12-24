package main

import (
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type metricPools struct {
	shared       *store.Pool
	documents    *docs.Service
	health       *store.HealthProbe
	listen       *store.PurposePool
	leases       *store.PurposePool
	outbox       *store.PurposePool
	relay        *store.PurposePool
	horizon      *store.PurposePool
	textTrees    *store.PurposePool
	githubLanes  *ratelimit.GraphQLLanes
	registration *processes.Registration
}

func (state *startupState) metricPools(registration *processes.Registration) metricPools {
	return metricPools{
		shared:       state.database.Pool,
		documents:    state.documentService,
		health:       state.health,
		listen:       state.listen,
		leases:       state.leasePool,
		outbox:       state.outboxPurpose,
		relay:        state.relayPurpose,
		horizon:      state.horizon,
		textTrees:    state.textTrees,
		githubLanes:  state.githubLanes,
		registration: registration,
	}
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
	rooms, roomAppends := p.documents.RoomPoolStats()
	bulk, targeted := p.githubLanes.Stats()
	all := [...]poolStat{
		{"requests", p.shared.Stat()},
		{"rooms", rooms},
		{"room-appends", roomAppends},
		{"health", p.health.Stat()},
		{"listen", p.listen.Stat()},
		{"leases", p.leases.Stat()},
		{"outbox", p.outbox.Stat()},
		{"relay", p.relay.Stat()},
		{"compaction", p.documents.CompactionPool().Stat()},
		{"horizon", p.horizon.Stat()},
		{"text-trees", p.textTrees.Stat()},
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
