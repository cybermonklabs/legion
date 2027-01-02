package requestkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// DocumentHooks are the lookups of an operation whose path names a document by its {id}. server is
// asked at each request, since a module is built before its server.
func DocumentHooks(server func() *core.Server) routing.Hooks {
	project := func(ctx context.Context, path routing.PathValues) (string, bool, error) {
		s := Of(server())
		return s.ProjectOfArtifact(ctx, s.Database(), path)
	}
	return routing.Hooks{
		Project:       project,
		DocumentOwner: project,
		ID: func(ctx context.Context, viewer any, _ routing.PathValues, _, prefix string) (string, error) {
			caller, _, ok := core.AdmittedCallerIn(ctx)
			if !ok {
				return "", core.ErrNoAdmittedCaller
			}
			s := server()
			return s.WholeID(ctx, s.Database(), "artifact", refs.Scope{}, prefix, caller,
				refs.Viewer{Origins: s.Deps.Origins, Projects: viewer.(model.Viewer), Documents: true})
		},
	}
}
