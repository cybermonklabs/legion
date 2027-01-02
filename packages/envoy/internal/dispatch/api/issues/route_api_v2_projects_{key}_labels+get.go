package issues

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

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
		Shape:    core.RouteShape{Status: http.StatusOK, Response: projectLabelsAnswer{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal},
	}
})

func (s *Server) listProjectLabels(w http.ResponseWriter, r *http.Request) {
	key, pool := r.PathValue("key"), s.StoreOf(r.Context()).Pool
	if _, err := s.LoadProject(r.Context(), pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	labels, err := ProjectLabels(r.Context(), pool, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, projectLabelsAnswer{Labels: labels})
}

// ProjectLabels is each label of an issue of project key once, in the order of the project's issue list.
func ProjectLabels(ctx context.Context, q core.Queryer, key string) ([]string, error) {
	rows, err := q.Query(ctx, `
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
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
