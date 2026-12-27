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
		binding, err := runReportUUID("binding_id", input.BindingID)
		if err != nil {
			return nil, err
		}
		team, err := runReportUUID("team_run", input.TeamRun)
		if err != nil {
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
		receipt := report.LaunchExecutionReceipt{}
		if proof := input.ScopeEnd; proof != nil {
			if !proof.Valid() {
				return nil, errorf(apicode.RunReportInput, "scope evidence requires a stopped generation or a launch that never started")
			}
			if proof.Session != stored.Session && (proof.Kind != report.TaskScopeStopped || proof.Session != "") {
				return nil, errReportStale
			}
			proof.At = proof.At.UTC().Truncate(time.Microsecond)
			receipt.ScopeEnd = new(*proof)
			// Confirmation can commit before the executing daemon saves the session locally.
			// The exact binding still names the witnessed process; keep Dispatch's session with it.
			proof.Session = stored.Session
			if prior := stored.ScopeEnd; prior != nil && (prior.Kind != proof.Kind || prior.Session != proof.Session ||
				prior.Generation != proof.Generation || !prior.At.Equal(proof.At)) {
				return nil, errorf(apicode.RunReportConflict, "the launch already holds different scope evidence")
			}
		}
		if input.ExecutionModel != nil && stored.Model != nil && *input.ExecutionModel != *stored.Model ||
			input.EndedAt != nil && stored.EndedAt != nil && !input.EndedAt.Equal(*stored.EndedAt) {
			return nil, errorf(apicode.RunReportConflict, "the launch already holds a different execution observation")
		}
		if (input.ExecutionModel == nil || stored.Model != nil) && (input.EndedAt == nil || stored.EndedAt != nil) &&
			(input.ScopeEnd == nil || stored.ScopeEnd != nil) {
			return receipt, nil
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
		return receipt, nil
	})
}
