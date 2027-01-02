package legion

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/earlierwork"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// EarlierWorkOperations binds the import of an issue's earlier work, and the check that goes before one
// of its starts, to handlers that run on the server that server answers. Package issues binds the rest
// of the set.
func EarlierWorkOperations(server func() *core.Server) []routing.Binding {
	handle, project := earlierWorkHandlers{server}, core.IssueProjectHook(server)
	return []routing.Binding{
		routing.Bind(earlierwork.ImportWork, handle.importWork, routing.Hooks{Project: project}),
		routing.Bind(earlierwork.ContinueImport, handle.continueImport, routing.Hooks{Project: project}),
		routing.Bind(earlierwork.CheckPreparedPull, handle.checkPreparedPull, routing.Hooks{}),
	}
}

type earlierWorkHandlers struct{ server func() *core.Server }

func (h earlierWorkHandlers) importWork(ctx context.Context, in *earlierwork.WorkImport) (*earlierwork.WorkImportAnswer, error) {
	s, input := &Server{Server: h.server()}, in.Body
	var dependencies issuekit.PlanDependencies
	var lock func(context.Context, pgx.Tx, core.IssueWriter, string) error
	if len(input.Plan.Tasks) != 0 {
		lock = func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, project string) error {
			dependencies = issuekit.PlanDependencies{}
			if !writer.ProvesProjectDaemon(project) {
				return nil
			}
			imported, err := workflowstore.HasTaskImport(ctx, tx, in.Issue)
			if err != nil || imported {
				return err
			}
			dependencies, err = issuekit.Of(s.Server).LockPlanDependencies(ctx, tx, issuekit.PlanLock{
				Caller: writer.CallerProject, Plan: workflowstore.ImportedPlan(in.Issue, input.Plan),
			})
			return err
		}
	}
	answer := &earlierwork.WorkImportAnswer{}
	_, err := s.changeTask(ctx, taskChange{issue: in.Issue, writer: writerOf(in.Callers()), lock: lock, run: func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, _ string) (any, bool, error) {
		if !writer.ProvesProjectDaemon(workflow.Project) {
			return nil, false, legionkit.ErrReportDaemon
		}
		var err error
		if input.ID, err = core.RunReportUUID("import_id", input.ID); err != nil {
			return nil, false, err
		}
		if input.Plan.ID != "" {
			if input.Plan.ID, err = core.RunReportUUID("plan.id", input.Plan.ID); err != nil {
				return nil, false, err
			}
		}
		for i := range input.Attempts {
			attempt := &input.Attempts[i]
			if attempt.ID, err = core.RunReportUUID("attempt.id", attempt.ID); err != nil {
				return nil, false, err
			}
			if attempt.TeamRun, err = core.RunReportUUID("attempt.team_run", attempt.TeamRun); err != nil {
				return nil, false, err
			}
		}
		var changed bool
		answer.Body, changed, err = workflow.Import(ctx, tx, input, writer.Actor, s.Clock().Now())
		if errors.Is(err, workflowstore.ErrPlanInput) {
			return nil, false, core.Errorf(apicode.PlanInput, "%s", err)
		}
		if err != nil || !changed {
			return answer.Body, changed, err
		}
		if lock != nil {
			if dependencies.Trees == nil {
				return nil, false, fmt.Errorf("the workflow import of %s writes a plan, and its write holds no issue tree", workflow.Issue)
			}
			if err := checkImportedTaskPlanDependencies(ctx, tx, writer.CallerProject, workflow, dependencies); err != nil {
				return nil, false, err
			}
		}
		var declared []model.Event
		if input.PersonWait != nil {
			if declared, err = s.importTaskPersonWait(ctx, tx, workflow.Issue, *input.PersonWait); err != nil {
				return nil, false, err
			}
		}
		notices, err := settleImportedRunReports(ctx, tx, s.Deps.Events, workflow.Issue, input.Attempts)
		return taskAnswerWithEvents{answer: answer.Body, Events: append(declared, notices...)}, true, err
	}})
	if err != nil {
		return nil, err
	}
	return answer, nil
}

func (h earlierWorkHandlers) continueImport(ctx context.Context, in *earlierwork.ImportContinuation) (*earlierwork.ImportContinuationAnswer, error) {
	s, input := &Server{Server: h.server()}, in.Body
	answer := &earlierwork.ImportContinuationAnswer{}
	_, err := s.changeTask(ctx, taskChange{issue: in.Issue, writer: writerOf(in.Callers()), run: func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, _ string) (any, bool, error) {
		if !writer.ProvesProjectDaemon(workflow.Project) {
			return nil, false, legionkit.ErrReportDaemon
		}
		if len(input.Attempt.Launches) != 1 || !text.IsSessionID(input.Attempt.Launches[0].Session) {
			return nil, false, core.ErrReportStale
		}
		for _, field := range []struct {
			name  string
			value *string
		}{
			{"import_id", &input.ID}, {"plan_id", &input.Plan}, {"attempt.id", &input.Attempt.ID},
			{"attempt.team_run", &input.Attempt.TeamRun}, {"binding_id", &input.Attempt.Launches[0].BindingID},
		} {
			id, err := core.RunReportUUID(field.name, *field.value)
			if err != nil {
				return nil, false, err
			}
			*field.value = id
		}
		var changed bool
		var err error
		answer.Body, changed, err = workflow.ContinueImport(ctx, tx, input, core.LegionDaemonSessionPrefix+workflow.Project)
		if err != nil || !changed || input.Attempt.Report == nil {
			return answer.Body, changed, err
		}
		notices, err := settleImportedRunReports(ctx, tx, s.Deps.Events, workflow.Issue, []report.TaskImportAttempt{input.Attempt})
		return taskAnswerWithEvents{answer: answer.Body, Events: notices}, true, err
	}})
	if err != nil {
		return nil, err
	}
	return answer, nil
}

func (h earlierWorkHandlers) checkPreparedPull(ctx context.Context, in *earlierwork.PreparedPullCheck) (*earlierwork.PreparedPullCheckAnswer, error) {
	writer, err := core.WriterOf(in.Callers(), nil)
	if err != nil {
		return nil, err
	}
	if access.HidesIssue(ctx, in.Issue) {
		return nil, errTaskIssueMissing
	}
	if err := validatePreparedPullCheck(in.Body, in.Members()); err != nil {
		return nil, err
	}
	answer, err := (&Server{Server: h.server()}).readPreparedPullCheck(ctx, writer, in.Issue, in.Body)
	if err != nil {
		return nil, err
	}
	return &earlierwork.PreparedPullCheckAnswer{Body: answer}, nil
}

func writerOf(callers routing.Callers) func(context.Context) (core.IssueWriter, error) {
	return func(context.Context) (core.IssueWriter, error) { return core.WriterOf(callers, nil) }
}
