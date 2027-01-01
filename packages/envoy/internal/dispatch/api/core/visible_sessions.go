package core

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// ProjectVisibleSessions says which of the sessions ids viewer sees now, by the rule of the list of agents (access.RosterSessionsSQL),
// also for a read of an earlier time.
func (s *Server) ProjectVisibleSessions(ctx context.Context, q Queryer, ids []string, viewer model.Viewer) (map[string]bool, error) {
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		seen := make(map[string]bool, len(ids))
		for _, id := range ids {
			seen[id] = true
		}
		return seen, nil
	}
	defer AuthTimeOf(ctx).Span()()
	seen, err := access.SeenSessions(asof.WithoutCut(ctx), q, ids, viewer)
	if err != nil {
		return nil, fmt.Errorf("read the sessions the caller sees: %w", err)
	}
	return seen, nil
}
