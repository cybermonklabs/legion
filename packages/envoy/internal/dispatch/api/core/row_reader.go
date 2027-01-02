package core

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WithRowReader gives read the caller of ctx as the reader of a repository's stored rows. Where something is hidden from the
// caller, q is the snapshot in which the request's own role read the projects that they see.
func (s *Server) WithRowReader(ctx context.Context, read func(q store.Queryer, reader delivery.RowReader) error) error {
	pool := s.StoreOf(ctx).Pool
	viewer, held := ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return read(pool, delivery.RowReader{EveryProject: true, Open: true})
	}
	return pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		misses, err := MissesProject(ctx, tx, viewer)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select p.key from projects p where `+access.ProjectClause("p.key", "$1"), access.VisibilityArgument(viewer))
		if err != nil {
			return fmt.Errorf("read the projects that the caller sees: %w", err)
		}
		projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read the projects that the caller sees: %w", err)
		}
		return read(tx, delivery.RowReader{Projects: projects, EveryProject: !misses, Open: viewer.Open})
	})
}
