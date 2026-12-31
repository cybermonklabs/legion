package issues

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) getIssueSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var summary core.IssueSummary
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select key, project_key, title, status from issues where key = $1
	`, r.PathValue("key")).Scan(&summary.Key, &summary.Project, &summary.Title, &summary.Status); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select a.id::text, a.slug, a.name, a.kind, `+core.SummaryLatestVersion+`, a.is_primary
		from artifacts a where a.issue_key = $1
		  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
		  and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id) order by a.created_at, a.id
	`, summary.Key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	summary.Documents, err = pgx.CollectRows(rows, pgx.RowToStructByPos[core.IssueSummaryDocument])
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, summary)
}
