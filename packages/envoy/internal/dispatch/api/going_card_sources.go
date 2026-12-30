package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *server) canReplayShortCard(ctx context.Context, id string, reader model.Actor) (bool, error) {
	viewer, err := s.ViewerOf(ctx, reader)
	if err != nil {
		return false, err
	}
	reader.Viewer = &viewer
	return refs.ShortCardSourcesReadable(ctx, s.Deps.Store.Pool, reader, id)
}
