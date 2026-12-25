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
		binding, err := runReportUUID("binding_id", input.BindingID)
		if err != nil {
			return nil, err
		}
		team, err := runReportUUID("team_run", input.TeamRun)
		if err != nil {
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
		stored, err := workflowstore.ReadTaskLaunchExecution(ctx, write.tx, write.issue, write.run, number)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errReportMissing
		}
		if err != nil {
			return nil, err
		}
		if !write.writer.provesProjectDaemon(stored.TeamProject) {
			return nil, errorf(apicode.RunReportForbidden, "only the task's executing daemon can record its launch observations")
		}
		if stored.TeamRun != team || stored.BindingID != binding {
			return nil, errReportStale
		}
		if input.ExecutionModel != nil && stored.Model != nil && *input.ExecutionModel != *stored.Model ||
			input.EndedAt != nil && stored.EndedAt != nil && !input.EndedAt.Equal(*stored.EndedAt) {
			return nil, errorf(apicode.RunReportConflict, "the launch already holds a different execution observation")
		}
		if (input.ExecutionModel == nil || stored.Model != nil) && (input.EndedAt == nil || stored.EndedAt != nil) {
			return struct{}{}, nil
		}
		if err := workflowstore.RecordTaskLaunchExecution(ctx, write.tx, write.issue, write.run, number, input); err != nil {
			return nil, err
		}
		// The issue's readers need a wake. A private executing daemon's identity is not part of it.
		event, err := s.appendEvent(ctx, write.tx, issueOwner(write.issue).event(
			report.TaskChangedEvent, model.Actor{Kind: "system", ID: "legion-launch-execution"}, report.TaskChanged{Task: stored.Task}))
		if err != nil {
			return nil, err
		}
		write.events = append(write.events, event)
		return struct{}{}, nil
	})
}
