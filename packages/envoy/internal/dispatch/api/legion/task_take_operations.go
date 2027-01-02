package legion

import (
	"context"

	legionops "github.com/sjawhar/envoy/dispatchops/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TaskTakeOperations binds the daemon's take of a task to a handler that runs on the server that server
// answers.
func TaskTakeOperations(server func() *core.Server) []routing.Binding {
	take := func(ctx context.Context, in *legionops.TakeInput) (*legionops.TakeAnswer, error) {
		s := &Server{Server: server()}
		grant, err := s.grantTask(ctx, taskTake{
			issue: in.Issue, task: in.Task, input: in.Body, returning: in.Return, returnMode: in.ReturnMode,
			requireArchitectSession: s.requiresOutsideTaskArchitectSession(in.Members()),
			writer:                  func(context.Context) (core.IssueWriter, error) { return core.WriterOf(in.Callers(), nil) },
		})
		if err != nil {
			return nil, err
		}
		return &legionops.TakeAnswer{Body: grant}, nil
	}
	return []routing.Binding{routing.Bind(legionops.Take, take, routing.Hooks{
		Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
			return core.IssueProject(ctx, server().Database(), path.PathValue("key"))
		},
	})}
}
