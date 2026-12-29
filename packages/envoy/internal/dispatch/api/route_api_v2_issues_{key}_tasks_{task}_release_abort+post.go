package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/release/abort", Caller: callerRule{Kind: callerTaskRelease}, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "Restore an exact native grant whose original launches received no STOP.",
		Handler:     s.abortProjectTaskRelease, Resource: "abort", Kind: kindSingleton, Key: "{task}",
		Body:         requestBody{Kind: bodyJSON, Type: report.ProjectTaskAbortInput{}},
		Shape:        routeShape{Status: http.StatusOK, Response: report.ProjectTaskAbortReceipt{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal,
			runReportMissingRefusal, runReportConflictRefusal},
	}
})

func (s *server) abortProjectTaskRelease(w http.ResponseWriter, r *http.Request) {
	input := v2Body[report.ProjectTaskAbortInput](r)
	s.mutateTask(w, r, "", true, func(ctx context.Context, tx pgx.Tx, writer issueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		if !writer.provesProjectDaemon(workflow.Project) {
			return nil, false, errReportDaemon
		}
		if _, err := runReportUUID("team_run", input.TeamRun); err != nil {
			return nil, false, err
		}
		if _, err := runReportUUID("attempt", input.Attempt); err != nil {
			return nil, false, err
		}
		slot, err := heldTaskRelease(writer, workflow, task, input.TeamRun)
		if err != nil {
			return nil, false, err
		}
		attempt := workflow.Attempt(slot.Attempt)
		if attempt == nil || attempt.ID != input.Attempt || attempt.TaskKey != slot.Key ||
			attempt.TeamProject != workflow.Project || attempt.TeamIssue != "" && attempt.TeamIssue != workflow.Issue ||
			workflow.RevokedByFold(attempt) || input.Operation <= 0 || input.ReleaseID != input.ProjectTaskReleaseIdentity.ReleaseID(workflow.Issue, slot.Key) {
			return nil, false, workflowstore.ErrTaskStale
		}
		if err := requireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt); err != nil {
			return nil, false, err
		}
		return workflow.AbortProjectTaskRelease(ctx, tx, slot, input)
	})
}
