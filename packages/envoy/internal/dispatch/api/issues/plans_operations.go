package issues

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/dispatchops/plans"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// PlanOperations binds the write of an issue's plan to a handler that runs on the server that server answers.
func PlanOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(plans.Write, func(ctx context.Context, in *plans.WriteInput) (*plans.WriteAnswer, error) {
			return (&Server{Server: server()}).putPlan(ctx, in)
		}, routing.Hooks{
			Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
				return core.IssueProject(ctx, server().Database(), path.PathValue("key"))
			},
			KeyedFor: func(_ context.Context, request *routing.Request) (routing.KeyedRule, bool) {
				return routing.KeyedRule{Unkeyed: true, KeyedInInvocation: true}, request.Body.(model.PlanRecordInput).PreviousVersion != nil
			},
			AuthorizeStoredSuccess: func(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
				return (&Server{Server: server()}).authorizeStoredPlanEdit(ctx, request, stored)
			},
		}),
	}
}

func (s *Server) putPlan(ctx context.Context, in *plans.WriteInput) (*plans.WriteAnswer, error) {
	body, callers := core.PlanRecordInput(in.Body), in.Callers()
	if err := s.RefuseMissingIssueV2(ctx, in.Issue); err != nil {
		return nil, err
	}
	record, err := s.writePlan(ctx, planPut{
		issue: in.Issue, id: in.ID, input: body,
		writer: func(context.Context) (core.IssueWriter, error) { return core.WriterOf(callers, body.Actor) },
		unchanged: func(stored workflowstore.Plan) bool {
			if stored.Document != nil && stored.TaskForm() && slices.ContainsFunc(stored.Tasks, func(task workflowstore.PlanTask) bool {
				return task.Text == ""
			}) {
				return false
			}
			return apiform.ChangesNothing(body, core.PlanHeld(body, stored), apiform.NoSetterRecorded, "")
		},
	})
	if err != nil {
		return nil, err
	}
	return &plans.WriteAnswer{Body: record}, nil
}
