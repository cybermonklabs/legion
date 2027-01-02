package requestkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// DocumentHooks are the hooks of an operation whose path names a document in {id}.
func DocumentHooks(server func() *core.Server) routing.Hooks {
	return routing.Hooks{
		Project: projectOf(server, (*Server).ProjectOfArtifact),
		ID: func(ctx context.Context, viewer any, _ routing.PathValues, _, prefix string) (string, error) {
			s := server()
			caller, human, _ := core.AdmittedCallerIn(ctx)
			return s.WholeID(ctx, s.Database(), "artifact", refs.Scope{}, prefix, caller,
				refs.Viewer{Human: human, Origins: s.Deps.Origins, Projects: viewer.(model.Viewer), Documents: true})
		},
	}
}

// IssueHooks are the hooks of an operation whose path names an issue in {key}.
func IssueHooks(server func() *core.Server) routing.Hooks {
	return routing.Hooks{Project: projectOf(server, (*Server).ProjectOfIssue)}
}

func projectOf(
	server func() *core.Server, read func(*Server, context.Context, core.Queryer, core.PathValues) (string, bool, error),
) func(context.Context, routing.PathValues) (string, bool, error) {
	return func(ctx context.Context, path routing.PathValues) (string, bool, error) {
		s := server()
		return read(Of(s), ctx, s.Database(), path)
	}
}
