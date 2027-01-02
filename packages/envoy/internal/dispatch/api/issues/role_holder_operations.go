package issues

import (
	"context"

	operations "github.com/sjawhar/envoy/dispatchops/legion"
	wire "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RoleHolderOperations binds the publication of an issue's whole role-holder set.
func RoleHolderOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{routing.Bind(operations.RoleHolders, func(ctx context.Context, in *operations.RoleHoldersInput) (*operations.RoleHoldersAnswer, error) {
		s := server()
		return core.InWriteSchema(ctx, s, func(ctx context.Context) (*operations.RoleHoldersAnswer, error) {
			if err := s.RefuseMissingIssueV2(ctx, in.Key); err != nil {
				return nil, err
			}
			writer, err := core.WriterOf(in.Callers(), in.Body.Actor)
			if err != nil {
				return nil, err
			}
			input := legionkit.IssueRoleHolderSetInput{Holders: in.Body.Holders, Actor: in.Body.Actor}
			stored, err := storeIssueRoleHolders(ctx, s, writer, in.Key, input, nil, sessionRoleHolderShape)
			if err != nil {
				return nil, err
			}
			return &operations.RoleHoldersAnswer{Body: wire.IssueRoleHolderSet{Issue: stored.Issue, Holders: stored.Holders}}, nil
		})
	}, routing.Hooks{
		Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
			return core.IssueProject(ctx, server().Database(), path.PathValue("key"))
		},
	})}
}
