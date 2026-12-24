package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type projectLabelsAnswer struct {
	Labels []string `json:"labels" required:"true" nullable:"false"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/labels", Auth: authAny, Versions: onlyV2, ProjectOf: projectPathProject,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "List the distinct label names used by open or closed issues in one project, in first occurrence " +
			"order of that project's issue list. Return no issue rows. 404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  s.listProjectLabels,
		Resource: "labels", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: projectLabelsAnswer{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal},
	}
})

func (s *server) listProjectLabels(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if _, err := s.loadProject(r.Context(), s.deps.Store.Pool, key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		select i.label
		from (
			select distinct on (item.label collate "C")
			       item.label, i.status, i.rank, i.created_at, i.key, item.position
			from issues i
			cross join lateral unnest(i.labels) with ordinality as item(label, position)
			where i.project_key = $1
			order by item.label collate "C", `+issueListOrder+`, item.position
		) i
		order by `+issueListOrder+`, i.position`, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	labels, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, projectLabelsAnswer{Labels: labels})
}
