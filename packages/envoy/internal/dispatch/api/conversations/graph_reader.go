package conversations

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) postGraphReader(ctx context.Context, caller model.Actor, id string) (model.Actor, error) {
	reader, err := s.GraphReader(ctx, caller)
	if err != nil {
		return model.Actor{}, err
	}
	_, owner, _, _, err := core.DirectPostOwner(ctx, s.Database(), id)
	if err != nil || owner == "" {
		return reader, err
	}
	return asPostOwner(reader, &owner), nil
}

func asPostOwner(reader model.Actor, owner *string) model.Actor {
	if owner == nil {
		return reader
	}
	return model.Actor{Kind: "session", ID: *owner, Proven: true, Viewer: reader.Viewer}
}
