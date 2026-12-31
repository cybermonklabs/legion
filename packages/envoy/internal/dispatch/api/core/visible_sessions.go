package core

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ProjectVisibleSessions says which of the sessions ids viewer sees now, by the rule of the list of agents (access.RosterSessionsSQL),
// also for a read of an earlier time.
//
// It asks for them in the order of their bytes. The statement looks the list up in three indexes in that order, and PostgreSQL
// sorts a list in any other order again for each.
func (s *Server) ProjectVisibleSessions(ctx context.Context, q Queryer, ids []string, viewer model.Viewer) (map[string]bool, error) {
	seen := make(map[string]bool, len(ids))
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		for _, id := range ids {
			seen[id] = true
		}
		return seen, nil
	}
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(asof.WithoutCut(ctx), access.RosterSessionsSQL, slices.Sorted(slices.Values(ids)), access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("query the sessions the caller sees: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan a session the caller sees: %w", err)
		}
		seen[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate the sessions the caller sees: %w", err)
	}
	return seen, nil
}
