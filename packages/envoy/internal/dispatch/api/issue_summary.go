package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type issueSummary struct {
	Key       string                 `json:"key"`
	Project   string                 `json:"project"`
	Title     string                 `json:"title"`
	Status    string                 `json:"status"`
	Documents []issueSummaryDocument `json:"documents"`
}

type issueSummaryDocument struct {
	ID            string `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	LatestVersion *int   `json:"latest_version"`
	Primary       bool   `json:"primary"`
}

type documentSummary struct {
	ID            string `json:"id"`
	Project       string `json:"project"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	LatestVersion *int   `json:"latest_version"`
}

const summaryLatestVersion = `(select max(v.number) from artifact_versions v where v.artifact_id = a.id)`

func (s *server) getIssueSummary(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	ctx := r.Context()
	var summary issueSummary
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select key, project_key, title, status from issues where key = $1
	`, r.PathValue("key")).Scan(&summary.Key, &summary.Project, &summary.Title, &summary.Status); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select a.id::text, a.slug, a.name, a.kind, `+summaryLatestVersion+`, a.is_primary
		from artifacts a where a.issue_key = $1
		  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
		  and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id) order by a.created_at, a.id
	`, summary.Key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	summary.Documents, err = pgx.CollectRows(rows, pgx.RowToStructByPos[issueSummaryDocument])
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, summary)
}

func (s *server) getProjectDocumentSummary(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	ctx := r.Context()
	q := s.deps.Store.Pool
	read := func(predicate string, args ...any) (documentSummary, error) {
		var summary documentSummary
		var deletedAt *time.Time
		var deletedBy []byte
		err := q.QueryRow(ctx, `
			select a.id::text, coalesce(a.project_key, ''), a.slug, a.name, a.kind, `+summaryLatestVersion+`,
			       ad.deleted_at, ad.deleted_by
			from artifacts a left join artifact_deletions ad on ad.artifact_id = a.id where `+predicate, args...).Scan(
			&summary.ID, &summary.Project, &summary.Slug, &summary.Name, &summary.Kind, &summary.LatestVersion,
			&deletedAt, &deletedBy,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return documentSummary{}, errorf(apicode.ArtifactNotFound, "artifact not found")
		}
		if err != nil {
			return documentSummary{}, err
		}
		deleted := model.Artifact{Slug: summary.Slug, Name: summary.Name, Project: summary.Project}
		if deleted.DeletedAt, deleted.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return documentSummary{}, err
		}
		if refusal := artifactDeletedError(deleted); refusal != nil {
			return documentSummary{}, refusal
		}
		return summary, nil
	}
	target := artifactTarget{Project: r.PathValue("key")}
	summary, err := resolveDocumentReference(ctx, s, q, target, r.PathValue("slug"),
		func(slug string) (documentSummary, error) {
			where, args := target.atSlug(slug)
			return read(where, args...)
		},
		func(id string) (documentSummary, error) { return read(`a.id = $1::uuid`, id) },
	)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, summary)
}
