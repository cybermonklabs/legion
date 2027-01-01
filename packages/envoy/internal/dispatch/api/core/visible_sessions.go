package core

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ProjectVisibleSessions says which of the sessions ids viewer sees now, by the rule of the list of agents (access.RosterSessionsSQL),
// also for a read of an earlier time.
func (s *Server) ProjectVisibleSessions(ctx context.Context, q Queryer, ids []string, viewer model.Viewer) (map[string]bool, error) {
	seen := make(map[string]bool, len(ids))
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		for _, id := range ids {
			seen[id] = true
		}
		return seen, nil
	}
	defer AuthTimeOf(ctx).Span()()
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		rows, err := q.Query(asof.WithoutCut(ctx), access.RosterSessionsSQL, ids, access.VisibilityArgument(viewer))
		if err != nil {
			return err
		}
		var id string
		_, err = pgx.ForEachRow(rows, []any{&id}, func() error {
			seen[id] = true
			return nil
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("query the sessions the caller sees: %w", err)
	}
	return seen, nil
}
