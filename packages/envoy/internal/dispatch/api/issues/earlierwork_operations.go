package issues

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/dispatchops/earlierwork"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// EarlierWorkOperations binds the writes of an issue's own steps and plan to handlers that run on the server
// that server answers. Package legion binds the rest of the set.
func EarlierWorkOperations(server func() *core.Server) []routing.Binding {
	handle, project := earlierWorkHandlers{server}, core.IssueProjectHook(server)
	return []routing.Binding{
		routing.Bind(earlierwork.WriteStep, handle.step, routing.Hooks{Project: project}),
		routing.Bind(earlierwork.WriteStepCommits, handle.stepCommits, routing.Hooks{Project: project}),
		routing.Bind(earlierwork.WriteStepExperiment, handle.stepExperiment, routing.Hooks{Project: project}),
		routing.Bind(earlierwork.WriteStepRating, handle.stepRating, routing.Hooks{Project: project}),
		routing.Bind(earlierwork.WritePlan, handle.plan, routing.Hooks{
			Project: project,
			KeyedFor: func(_ context.Context, request *routing.Request) (routing.KeyedRule, bool) {
				return routing.KeyedRule{Unkeyed: true, KeyedInInvocation: true}, request.Body.(earlierwork.PlanRecordInput).PreviousVersion != nil
			},
			AuthorizeStoredSuccess: func(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
				return (&Server{Server: server()}).authorizeStoredPlanEdit(ctx, request, stored)
			},
		}),
	}
}

type earlierWorkHandlers struct{ server func() *core.Server }

func (h earlierWorkHandlers) step(ctx context.Context, in *earlierwork.StepInput) (*earlierwork.StepAnswer, error) {
	s, body := &Server{Server: h.server()}, in.Body
	put, err := s.stepPutBy(ctx, in.Callers(), in.Issue, in.ID, body.Actor)
	if err != nil {
		return nil, err
	}
	put.unchanged = func(stored workflowstore.StepRead) bool {
		held := body
		held.StepRun = stepHeld(body.StepRun, stored)
		if body.StartOrdinal != nil {
			held.StartOrdinal = stored.StartOrdinal
		}
		return apiform.ChangesNothing(body, held, apiform.NoSetterRecorded, "")
	}
	return stepAnswer(s.writeStepRun(ctx, put, body))
}

func (h earlierWorkHandlers) stepCommits(ctx context.Context, in *earlierwork.StepCommits) (*earlierwork.StepAnswer, error) {
	s := &Server{Server: h.server()}
	put, err := s.stepPutBy(ctx, in.Callers(), in.Issue, in.ID, in.Body.Actor)
	if err != nil {
		return nil, err
	}
	return stepAnswer(s.writeStepCommits(ctx, put, in.Body))
}

func (h earlierWorkHandlers) stepExperiment(ctx context.Context, in *earlierwork.StepExperiment) (*earlierwork.StepAnswer, error) {
	s, body := &Server{Server: h.server()}, in.Body
	put, err := s.stepPutBy(ctx, in.Callers(), in.Issue, in.ID, body.Actor)
	if err != nil {
		return nil, err
	}
	put.unchanged = func(stored workflowstore.StepRead) bool {
		return apiform.ChangesNothing(body, experimentHeld(body, stored), apiform.NoSetterRecorded, "")
	}
	return stepAnswer(s.writeStepExperiment(ctx, put, body))
}

func (h earlierWorkHandlers) stepRating(ctx context.Context, in *earlierwork.StepRating) (*earlierwork.StepAnswer, error) {
	s, body := &Server{Server: h.server()}, in.Body
	put, err := s.stepPutBy(ctx, in.Callers(), in.Issue, in.ID, body.Actor)
	if err != nil {
		return nil, err
	}
	body.RatingReason = core.LineFeedsOf(body.RatingReason)
	put.unchanged = func(stored workflowstore.StepRead) bool {
		return apiform.ChangesNothing(body, ratingHeld(body, stored), apiform.NoSetterRecorded, "")
	}
	return stepAnswer(s.writeStepRating(ctx, put, body))
}

func (h earlierWorkHandlers) plan(ctx context.Context, in *earlierwork.PlanWrite) (*earlierwork.PlanAnswer, error) {
	s, body, callers := &Server{Server: h.server()}, core.PlanRecordInput(in.Body), in.Callers()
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
	return &earlierwork.PlanAnswer{Body: record}, nil
}

func stepAnswer(record model.StepRecord, err error) (*earlierwork.StepAnswer, error) {
	if err != nil {
		return nil, err
	}
	return &earlierwork.StepAnswer{Body: record}, nil
}

// stepPutBy is a write of the run id of issue by its caller, and an error where the issue is none that
// the caller sees. A caller whose credential acts for a person writes as that person. The caller rules of
// the writes that only the daemon makes have refused such a credential before.
func (s *Server) stepPutBy(ctx context.Context, callers routing.Callers, issue, id string, supplied *model.Actor) (stepPut, error) {
	if err := s.RefuseMissingIssueV2(ctx, issue); err != nil {
		return stepPut{}, err
	}
	put := stepPut{issue: issue, id: id, unmade: apicode.StepNotFound}
	caller, _, err := callers.Admitted()
	if err != nil {
		return stepPut{}, err
	}
	if !caller.(model.Actor).Credential.Holds(model.ScopePerson) {
		put.actor, err = writerOf(callers, supplied)
		return put, err
	}
	person, err := callers.Person()
	if err != nil {
		return stepPut{}, err
	}
	put.assignee = true
	put.actor, err = s.ActThroughBodySession(ctx, person.(model.Actor), supplied)
	return put, err
}
