package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type projectLabelsAnswer struct {
	Labels []string `json:"labels" required:"true" nullable:"false"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/labels", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, OnRequestPool: true,
		Read: core.ReadNoHistory,
		Description: "List the distinct label names used by open or closed issues in one project, in first occurrence " +
			"order of that project's issue list. Return no issue rows. 404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  (&Server{Server: s}).listProjectLabels,
		Resource: "labels", Kind: routing.KindReport,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: projectLabelsAnswer{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})

func (s *Server) listProjectLabels(w http.ResponseWriter, r *http.Request) {
	var exists bool
	var labels []string
	if err := s.StoreOf(r.Context()).Pool.QueryRow(r.Context(), `
		select exists (select from projects where key = $1), array(
			select i.label
			from (
				select distinct on (item.label collate "C")
				       item.label, i.status, i.rank, i.created_at, i.key, item.position
				from issues i
				cross join lateral unnest(i.labels) with ordinality as item(label, position)
				where i.project_key = $1
				order by item.label collate "C", `+IssueListOrder+`, item.position
			) i
			order by `+IssueListOrder+`, i.position)`, r.PathValue("key")).Scan(&exists, &labels); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !exists {
		s.WriteHandlerError(w, r, core.ErrProjectNotFound())
		return
	}
	routing.WriteJSON(w, http.StatusOK, projectLabelsAnswer{Labels: labels})
}
