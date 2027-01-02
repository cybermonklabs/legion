package legion

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/workflow-wait-candidates", Caller: routing.Caller{Kind: routing.CallerReportDaemon}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, Read: core.ReadNoHistory, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		Description: "The project's proven daemon reads which of its issues have unended native task waits. The issue workflow read determines which waits still stand.",
		Handler:     (&Server{Server: s}).listTaskWaitCandidates, Resource: "workflow-wait-candidates", Kind: routing.KindCollection,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: report.TaskWaitCandidates{}},
		NoCommand: "program-only:task-workflow",
		Refusals:  []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal},
	}
})

func (s *Server) listTaskWaitCandidates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	project := r.PathValue("key")
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	if !writer.ProvesProjectDaemon(project) {
		s.WriteHandlerError(w, r, legionkit.ErrReportDaemon)
		return
	}
	_, found, err := core.ProjectVisibility(ctx, s.Deps.Store.Pool, project)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !found {
		core.WriteError(w, r, apicode.ProjectNotFound, "project not found")
		return
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		with candidates as materialized (
			select distinct issue_key from workflow_task_waits where ended_at is null
		)
		select c.issue_key from candidates c join issues i on i.key = c.issue_key
		where i.project_key = $1 order by c.issue_key`, project)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, report.TaskWaitCandidates{Issues: issues})
}
