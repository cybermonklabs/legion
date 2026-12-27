package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/launches/{number}/execution", Auth: authBearer, Versions: onlyV2,
		Sight: sightPath,
		Description: "Record the resolved execution model or confirmed end time for an exact task launch. The proven daemon of " +
			"the team that took the attempt supplies its stored team run and binding ID. Repeating the same observation succeeds. " +
			"Replacing an existing observation is refused. This writes facts for an existing launch even after it has retired.",
		Handler: s.putTaskLaunchExecution, Resource: "launch-execution", Kind: kindSingleton,
		Body: requestBody{Kind: bodyJSON, Type: report.LaunchExecution{}}, Shape: routeShape{Status: http.StatusOK, Response: struct{}{}},
		Scope: scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true, NoCommand: "program-only:launch-execution",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal,
			runReportMissingRefusal, runReportConflictRefusal},
	}
})

func (s *server) putTaskLaunchExecution(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, false, func(write *runReportWrite) (any, error) {
		input := v2Body[report.LaunchExecution](r)
		number, err := runReportLaunchNumber(r)
		if err != nil {
			return nil, err
		}
		if input.BindingID, err = runReportUUID("binding_id", input.BindingID); err != nil {
			return nil, err
		}
		if input.TeamRun, err = runReportUUID("team_run", input.TeamRun); err != nil {
			return nil, err
		}
		if input.ExecutionModel == nil && input.EndedAt == nil ||
			input.ExecutionModel != nil && !contracts.StepAgentTextHolds(*input.ExecutionModel) ||
			input.EndedAt != nil && input.EndedAt.IsZero() {
			return nil, errorf(apicode.RunReportInput, "an execution observation requires a model name or a nonzero end time")
		}
		if input.EndedAt != nil {
			// Keep exact replay consistent with PostgreSQL's timestamp precision.
			input.EndedAt = new(input.EndedAt.UTC().Truncate(time.Microsecond))
		}
		ctx := r.Context()
		project := write.writer.callerProject
		if !write.writer.provesProjectDaemon(project) {
			project = ""
		}
		task, changed, err := workflowstore.RecordTaskLaunchExecution(ctx, write.tx, write.issue, write.run, number, project, input)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, errReportMissing
		case errors.Is(err, workflowstore.ErrTaskExecutionAuthority):
			return nil, errorf(apicode.RunReportForbidden, "%s", err)
		case errors.Is(err, workflowstore.ErrTaskExecutionConflict):
			return nil, errorf(apicode.RunReportConflict, "%s", err)
		case err != nil:
			return nil, taskWriteError(err)
		case !changed:
			return struct{}{}, nil
		}
		// The issue's readers need a wake. A private executing daemon's identity is not part of it.
		event, err := s.appendEvent(ctx, write.tx, issueOwner(write.issue).event(
			report.TaskChangedEvent, model.Actor{Kind: "system", ID: "legion-launch-execution"}, report.TaskChanged{Task: task}))
		if err != nil {
			return nil, err
		}
		write.events = append(write.events, event)
		return struct{}{}, nil
	})
}
