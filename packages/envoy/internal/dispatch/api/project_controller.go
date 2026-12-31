package api

import (
	"context"

	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (s *server) refuseUnseenProject(ctx context.Context, actor model.Actor, key string) error {
	viewer, err := s.ViewerAt(ctx, actor)
	if err != nil {
		return err
	}
	if _, sees := slices.BinarySearch(viewer.Sees, key); !sees {
		return core.ErrProjectNotFound()
	}
	return nil
}
