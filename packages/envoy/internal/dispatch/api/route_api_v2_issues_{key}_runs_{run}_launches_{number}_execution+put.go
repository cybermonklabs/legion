package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsTaskInputs, store.OwnerReadsTaskWorkflow},
		Method:     http.MethodPut, Pattern: "/issues/{key}/runs/{run}/launches/{number}/execution", Caller: callerRule{Kind: callerTaskExecutionDaemon}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Record execution observations for an exact task launch, even after it retires. The proven executing daemon supplies " +
			"the stored team run and binding ID. Outside task release requires distinct scope evidence: an exact stopped generation or a fenced launch that never started. " +
			"Repeating the same observation succeeds; replacing it is refused.",
		Handler: s.putTaskLaunchExecution, Resource: "launch-execution", Kind: kindSingleton,
		Body: requestBody{Kind: bodyJSON, Type: report.LaunchExecution{}}, Shape: routeShape{Status: http.StatusOK, Response: report.LaunchExecutionReceipt{}},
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
		if input.ExecutionModel == nil && input.EndedAt == nil && input.ScopeEnd == nil ||
			input.ExecutionModel != nil && !contracts.StepAgentTextHolds(*input.ExecutionModel) ||
			input.EndedAt != nil && input.EndedAt.IsZero() {
			return nil, errorf(apicode.RunReportInput, "an execution observation requires a model name, a nonzero end time, or scope evidence")
		}
		if input.EndedAt != nil {
			// Keep exact replay consistent with PostgreSQL's timestamp precision.
			input.EndedAt = new(input.EndedAt.UTC().Truncate(time.Microsecond))
		}
		ctx := r.Context()
		task, changed, err := workflowstore.RecordTaskLaunchExecution(ctx, write.tx, write.issue, write.run, number, write.writer.callerProject, input)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, errReportMissing
		case errors.Is(err, workflowstore.ErrTaskExecutionAuthority):
			return nil, errorf(apicode.RunReportForbidden, "%s", err)
		case errors.Is(err, workflowstore.ErrTaskScopeInput):
			return nil, errorf(apicode.RunReportInput, "%s", err)
		case errors.Is(err, workflowstore.ErrTaskStale):
			return nil, errReportStale
		case errors.Is(err, workflowstore.ErrTaskExecutionConflict), errors.Is(err, workflowstore.ErrTaskScopeConflict):
			return nil, errorf(apicode.RunReportConflict, "%s", err)
		case err != nil:
			return nil, taskWriteError(err)
		}
		// The receipt echoes the scope evidence at PostgreSQL's precision, so an exact replay
		// compares equal; Dispatch keeps the launch's own session with the stored copy.
		receipt := report.LaunchExecutionReceipt{}
		if proof := input.ScopeEnd; proof != nil {
			echo := *proof
			echo.At = echo.At.UTC().Truncate(time.Microsecond)
			receipt.ScopeEnd = &echo
		}
		if !changed {
			return receipt, nil
		}
		// The issue's readers need a wake. A private executing daemon's identity is not part of it.
		event, err := s.appendEvent(ctx, write.tx, issueOwner(write.issue).event(
			report.TaskChangedEvent, model.Actor{Kind: "system", ID: "legion-launch-execution"}, report.TaskChanged{Task: task}))
		if err != nil {
			return nil, err
		}
		write.events = append(write.events, event)
		return receipt, nil
	})
}
