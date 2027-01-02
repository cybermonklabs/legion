package requestkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// DocumentHooks are the hooks of an operation whose path names a document in {id}.
func DocumentHooks(server func() *core.Server) routing.Hooks {
	return routing.Hooks{
		Project: projectOf(server, (*Server).ProjectOfArtifact),
		ID: func(ctx context.Context, viewer any, _ routing.PathValues, _, prefix string) (string, error) {
			s := server()
			caller, _, _ := core.AdmittedCallerIn(ctx)
			return core.WholeID(ctx, s.Database(), "artifact", refs.Scope{}, prefix, caller,
				refs.Viewer{Origins: s.Deps.Origins, Projects: viewer.(model.Viewer), Documents: true})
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

// WriterOf is the actor that an operation records for its write: the one that the request names, where the
// caller may name it, or else the caller.
func WriterOf(callers routing.Callers, supplied *model.Actor) (model.Actor, error) {
	actor, err := callers.From(supplied)
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}

// WantsTrees says whether the request of ctx asks for the trees of the texts in its answer.
func WantsTrees(ctx context.Context) bool {
	request, _ := routing.RequestOf(ctx)
	return texttrees.WantedBy(request.Headers)
}
