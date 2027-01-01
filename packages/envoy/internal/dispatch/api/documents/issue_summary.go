package documents

import (
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func (s *Server) getProjectDocumentSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := s.Deps.Store.Pool
	read := func(predicate string, args ...any) (DocumentSummary, error) {
		var summary DocumentSummary
		var deletedAt *time.Time
		var deletedBy []byte
		err := q.QueryRow(ctx, `
			select a.id::text, coalesce(a.project_key, ''), a.slug, a.name, a.kind, `+issuekit.SummaryLatestVersion+`,
			       ad.deleted_at, ad.deleted_by
			from artifacts a left join artifact_deletions ad on ad.artifact_id = a.id where `+predicate, args...).Scan(
			&summary.ID, &summary.Project, &summary.Slug, &summary.Name, &summary.Kind, &summary.LatestVersion,
			&deletedAt, &deletedBy,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return DocumentSummary{}, core.Errorf(apicode.ArtifactNotFound, "artifact not found")
		}
		if err != nil {
			return DocumentSummary{}, err
		}
		deleted := model.Artifact{Slug: summary.Slug, Name: summary.Name}
		if deleted.DeletedAt, deleted.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return DocumentSummary{}, err
		}
		if refusal := core.ArtifactDeletedError(deleted); refusal != nil {
			return DocumentSummary{}, refusal
		}
		return summary, nil
	}
	target := core.ArtifactTarget{Project: r.PathValue("key")}
	summary, err := resolveDocumentReference(ctx, s.Server, q, target, r.PathValue("slug"),
		func(slug string) (DocumentSummary, error) {
			where, args := target.AtSlug(slug)
			return read(where, args...)
		},
		func(id string) (DocumentSummary, error) { return read(`a.id = $1::uuid`, id) },
	)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, summary)
}

type DocumentSummary struct {
	ID            string `json:"id"`
	Project       string `json:"project"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	LatestVersion *int   `json:"latest_version"`
}
