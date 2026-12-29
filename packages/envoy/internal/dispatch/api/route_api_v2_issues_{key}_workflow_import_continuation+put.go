package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsTaskInputs, store.OwnerReadsTaskWorkflow},
		Method:     http.MethodPut, Pattern: "/issues/{key}/workflow/import/continuation", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight:       sightPath,
		Description: "Continue one worker the earlier daemon started during rollback. The selected import, team, inputs, positional run and session must still match. An exact retry returns the stored run identity.",
		Handler:     s.continueTaskImport, Resource: "workflow-import-continuation", Kind: kindItem,
		Body:  requestBody{Kind: bodyJSON, Type: workflowstore.TaskImportContinuation{}},
		Shape: routeShape{Status: http.StatusOK, Response: workflowstore.TaskContinuationReceipt{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		NoCommand: "program-only:workflow-import-continuation",
		Refusals:  documentRefusals(undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal, runReportConflictRefusal),
	}
})

func (s *server) continueTaskImport(w http.ResponseWriter, r *http.Request) {
	s.mutateTask(w, r, "", false, func(ctx context.Context, tx pgx.Tx, writer issueWriter, workflow *workflowstore.TaskWorkflow, _ string) (any, bool, error) {
		if !writer.provesProjectDaemon(workflow.Project) {
			return nil, false, errReportDaemon
		}
		input := v2Body[workflowstore.TaskImportContinuation](r)
		if len(input.Attempt.Launches) != 1 || !text.IsSessionID(input.Attempt.Launches[0].Session) {
			return nil, false, errReportStale
		}
		for _, field := range []struct {
			name  string
			value *string
		}{
			{"import_id", &input.ID}, {"plan_id", &input.Plan}, {"attempt.id", &input.Attempt.ID},
			{"attempt.team_run", &input.Attempt.TeamRun}, {"binding_id", &input.Attempt.Launches[0].BindingID},
		} {
			id, err := runReportUUID(field.name, *field.value)
			if err != nil {
				return nil, false, err
			}
			*field.value = id
		}
		answer, changed, err := workflow.ContinueImport(ctx, tx, input, legionDaemonSessionPrefix+workflow.Project)
		if err != nil || !changed || input.Attempt.Report == nil {
			return answer, changed, err
		}
		return answer, true, s.settleImportedRunReports(ctx, tx, writer, workflow.Issue, []workflowstore.TaskImportAttempt{input.Attempt})
	})
}
