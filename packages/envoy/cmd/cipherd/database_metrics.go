package main

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/metrics"
)

// registerDatabasePools uses the serving broker's registry and actual pools. The
// configured maximum is fixed for each pool's lifetime, so read it once here.
func registerDatabasePools(registry *metrics.Registry, request, work *pgxpool.Pool) {
	samples := []metrics.GaugeSample{
		{Labels: [][2]string{{"pool", "request"}}, Value: int64(request.Config().MaxConns)},
		{Labels: [][2]string{{"pool", "work"}}, Value: int64(work.Config().MaxConns)},
	}
	registry.NewGaugeSetFunc("broker_db_pool_max_connections", "Configured maximum connections in each broker database pool.", func() []metrics.GaugeSample {
		return samples
	})
}
