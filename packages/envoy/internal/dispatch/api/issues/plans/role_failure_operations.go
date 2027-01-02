package plans

import (
	"context"

	legionops "github.com/sjawhar/envoy/dispatchops/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RoleFailureOperations binds the record of a failed agent of an issue to a handler that runs on the
// server that server answers.
func RoleFailureOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(legionops.RecordRoleFailure, func(ctx context.Context, in *legionops.RoleFailureRequest) (*legionops.RoleFailureAnswer, error) {
			s := &Server{Server: server()}
			if err := s.RefuseUnseenIssueV2(ctx, in.Issue); err != nil {
				return nil, err
			}
			writer, err := core.WriterOf(in.Callers(), in.Body.Actor)
			if err != nil {
				return nil, err
			}
			status, recorded, err := s.recordFailure(ctx, writer, in.Issue, roleFailureInput(in.Body))
			if err != nil {
				return nil, err
			}
			return &legionops.RoleFailureAnswer{Status: status, Body: legionops.RoleFailureRecorded(recorded)}, nil
		}, routing.Hooks{
			Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
				return core.IssueProject(ctx, server().Database(), path.PathValue("key"))
			},
		}),
	}
}
