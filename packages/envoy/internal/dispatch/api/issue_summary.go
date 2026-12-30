package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *server) getIssueSummary(w http.ResponseWriter, r *http.Request) {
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

func (s *server) getProjectDocumentSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := s.Deps.Store.Pool
	read := func(predicate string, args ...any) (core.DocumentSummary, error) {
		var summary core.DocumentSummary
		var deletedAt *time.Time
		var deletedBy []byte
		err := q.QueryRow(ctx, `
			select a.id::text, coalesce(a.project_key, ''), a.slug, a.name, a.kind, `+core.SummaryLatestVersion+`,
			       ad.deleted_at, ad.deleted_by
			from artifacts a left join artifact_deletions ad on ad.artifact_id = a.id where `+predicate, args...).Scan(
			&summary.ID, &summary.Project, &summary.Slug, &summary.Name, &summary.Kind, &summary.LatestVersion,
			&deletedAt, &deletedBy,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return core.DocumentSummary{}, core.Errorf(apicode.ArtifactNotFound, "artifact not found")
		}
		if err != nil {
			return core.DocumentSummary{}, err
		}
		deleted := model.Artifact{Slug: summary.Slug, Name: summary.Name}
		if deleted.DeletedAt, deleted.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return core.DocumentSummary{}, err
		}
		if refusal := core.ArtifactDeletedError(deleted); refusal != nil {
			return core.DocumentSummary{}, refusal
		}
		return summary, nil
	}
	target := core.ArtifactTarget{Project: r.PathValue("key")}
	summary, err := resolveDocumentReference(ctx, s, q, target, r.PathValue("slug"),
		func(slug string) (core.DocumentSummary, error) {
			where, args := target.AtSlug(slug)
			return read(where, args...)
		},
		func(id string) (core.DocumentSummary, error) { return read(`a.id = $1::uuid`, id) },
	)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, summary)
}
