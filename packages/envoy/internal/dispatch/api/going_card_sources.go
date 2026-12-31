package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *server) canReplayShortCard(ctx context.Context, id string, reader model.Actor) (bool, error) {
	viewer, err := access.Resolve(ctx, s.Deps.Store.Pool, reader)
	if err != nil {
		return false, err
	}
	if viewer.AnyPrivate {
		// A project can turn private while the answer streams.
		if _, err := s.readGoingRequest(ctx, id, reader); err != nil {
			return false, err
		}
	}
	return refs.ShortCardSourcesReadable(ctx, s.Deps.Store.Pool, viewer, id)
}
