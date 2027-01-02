package legion

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/issuecalls"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// IssueCallOperations binds the calls about an issue that read its workflow to handlers that run on
// the server that server answers.
func IssueCallOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(issuecalls.Workflow, func(ctx context.Context, in *issuecalls.WorkflowInput) (*issuecalls.WorkflowAnswer, error) {
			s := Of(server())
			if err := s.RefuseMissingIssueV2(ctx, in.Key); err != nil {
				return nil, err
			}
			caller, err := core.OperationCallerOf(ctx)
			if err != nil {
				return nil, err
			}
			workflow, err := s.issueWorkflowFor(ctx, in.Key, caller.Actor, caller.Project, in.TaskReturn)
			if err != nil {
				return nil, err
			}
			return &issuecalls.WorkflowAnswer{Vary: []string{report.TaskReturnModeHeader}, Body: workflow}, nil
		}, routing.Hooks{}),
	}
}
