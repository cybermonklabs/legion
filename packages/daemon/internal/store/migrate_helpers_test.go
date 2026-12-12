package store

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// acquire is the test-only raw connection used by plan and migration tests.
func (p *Pool) acquire(ctx context.Context) (*pgxpool.Conn, func(), error) {
	return p.pg.Acquire(ctx)
}

// migrate exercises the layer's migrator on a test-supplied migration set.
func (s *Store) migrate(ctx context.Context, all []migrations.Migration) (int, error) {
	return s.pool.pg.Migrate(ctx, all)
}

// apply exercises the layer's migrator on a single test-supplied migration.
func (s *Store) apply(ctx context.Context, migration migrations.Migration) (bool, error) {
	n, err := s.pool.pg.Migrate(ctx, []migrations.Migration{migration})
	return n == 1, err
}
