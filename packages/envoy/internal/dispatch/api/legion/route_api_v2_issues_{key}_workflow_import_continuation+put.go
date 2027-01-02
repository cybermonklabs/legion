package legion

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{LeftOut: "only the issue's daemon may write it"},

		Method: http.MethodPut, Pattern: "/issues/{key}/workflow/import/continuation", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: "Continue one worker the earlier daemon started during rollback. The selected import, team, inputs, positional run and session must still match. An exact retry returns the stored run identity.",
		Handler:     (&Server{Server: s}).continueTaskImport, Resource: "workflow-import-continuation", Kind: routing.KindItem,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: workflowstore.TaskImportContinuation{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: workflowstore.TaskContinuationReceipt{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		NoCommand: "program-only:workflow-import-continuation",
		Refusals: core.DocumentRefusals(core.SelectedPlanRefusals(core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal, legionkit.RunReportConflictRefusal,
			core.ProjectNotCoveredRefusal)...),
	}
})

func (s *Server) continueTaskImport(w http.ResponseWriter, r *http.Request) {
	s.mutateTask(w, r, false, func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, _ string) (any, bool, error) {
		if !writer.ProvesProjectDaemon(workflow.Project) {
			return nil, false, legionkit.ErrReportDaemon
		}
		input := core.V2Body[workflowstore.TaskImportContinuation](r)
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
		answer, changed, err := workflow.ContinueImport(ctx, tx, input, core.LegionDaemonSessionPrefix+workflow.Project)
		if err != nil || !changed || input.Attempt.Report == nil {
			return answer, changed, err
		}
		notices, err := settleImportedRunReports(ctx, tx, s.Deps.Events, workflow.Issue, []workflowstore.TaskImportAttempt{input.Attempt})
		return taskAnswerWithEvents{answer: answer, Events: notices}, true, err
	})
}
