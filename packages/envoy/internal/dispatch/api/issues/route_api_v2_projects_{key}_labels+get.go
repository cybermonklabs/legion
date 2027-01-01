package issues

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type projectLabelsAnswer struct {
	Labels []string `json:"labels" required:"true" nullable:"false"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/labels", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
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
	key := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `
		select i.label
		from (
			select distinct on (item.label collate "C")
			       item.label, i.status, i.rank, i.created_at, i.key, item.position
			from issues i
			cross join lateral unnest(i.labels) with ordinality as item(label, position)
			where i.project_key = $1
			order by item.label collate "C", `+IssueListOrder+`, item.position
		) i
		order by `+IssueListOrder+`, i.position`, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	labels, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, projectLabelsAnswer{Labels: labels})
}
