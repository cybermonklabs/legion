package api

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func (s *server) canReplayShortCard(ctx context.Context, id string, reader model.Actor) (bool, error) {
	viewer, err := access.Resolve(ctx, s.deps.Store.Pool, reader)
	if err != nil {
		return false, err
	}
	return refs.ShortCardSourcesReadable(ctx, s.deps.Store.Pool, viewer, id)
}
