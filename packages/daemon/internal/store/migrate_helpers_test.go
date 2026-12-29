package store

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

func (s *Store) apply(ctx context.Context, migration migrations.Migration) (bool, error) {
	applied, err := s.pool.pg.Migrate(ctx, []migrations.Migration{migration})
	return applied == 1, err
}

func (s *Store) migrate(ctx context.Context, all []migrations.Migration) (int, error) {
	return s.pool.pg.Migrate(ctx, all)
}
