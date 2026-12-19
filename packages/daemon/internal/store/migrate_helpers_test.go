package store

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// apply applies migration alone, as Migrate applies each one, and reports whether it ran: a test
// takes a database through a set or an order it crafts, such as a migration merged out of order.
func (s *Store) apply(ctx context.Context, migration migrations.Migration) (bool, error) {
	applied, err := s.pool.pg.Migrate(ctx, []migrations.Migration{migration})
	return applied == 1, err
}

// migrate is Migrate over a set of migrations the test crafts, rather than the set the binary
// embeds.
func (s *Store) migrate(ctx context.Context, all []migrations.Migration) (int, error) {
	return s.pool.pg.Migrate(ctx, all)
}
