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
		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/release/close-exact", Caller: callerRule{Kind: callerTaskRelease}, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "Close a held task as its executing daemon if its exact launch census matches.",
		Handler:     s.closeProjectTaskExact, Resource: "close-exact", Kind: kindSingleton, Key: "{task}",
		Body:         requestBody{Kind: bodyJSON, Type: report.TaskExactCloseInput{}},
		Shape:        routeShape{Status: http.StatusOK, Response: report.TaskRelease{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal,
			runReportMissingRefusal, runReportConflictRefusal},
	}
})

func (s *server) closeProjectTaskExact(w http.ResponseWriter, r *http.Request) {
	s.mutateTask(w, r, "", true, func(ctx context.Context, tx pgx.Tx, writer issueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		if !writer.provesProjectDaemon(writer.callerProject) {
			return nil, false, errReportDaemon
		}
		input := v2Body[report.TaskExactCloseInput](r)
		team, err := runReportUUID("team_run", input.TeamRun)
		if err != nil {
			return nil, false, err
		}
		attempt, err := runReportUUID("attempt", input.Attempt)
		if err != nil {
			return nil, false, err
		}
		release, err := runReportUUID("release_id", input.ReleaseID)
		if err != nil {
			return nil, false, err
		}
		slot, err := heldTaskRelease(writer, workflow, task, team)
		if err != nil {
			return nil, false, err
		}
		if slot.Attempt != attempt {
			return nil, false, workflowstore.ErrTaskStale
		}
		return workflow.CloseProjectTaskExact(ctx, tx, slot, release, input.ExpectedLaunches, func() (report.TaskRelease, bool, error) {
			return workflow.CloseTask(ctx, tx, slot, release, false)
		})
	})
}
