package going

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func (s *Server) canReplayShortCard(ctx context.Context, id string, reader model.Actor) (bool, error) {
	viewer, err := access.Resolve(ctx, s.Deps.Store.Pool, reader)
	if err != nil {
		return false, err
	}
	if !access.SeesEveryRow(viewer) {
		// A project can turn private, or a limited member can leave it, while the answer streams.
		if _, err := s.ReadGoingRequest(ctx, id, reader); err != nil {
			return false, err
		}
	}
	return refs.ShortCardSourcesReadable(ctx, s.Deps.Store.Pool, viewer, id)
}
