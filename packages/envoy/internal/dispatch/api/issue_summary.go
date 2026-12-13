package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The summary reads serve what a rendered dispatch:// reference shows, an issue's title and status
// and a document's name, kind and latest version, at a cost a page linking a hundred items can pay
// on every event that touches them: the full reads (GET /api/v1/issues/{key}, GET
// /api/v1/projects/{key}/artifacts/{slug}) read every version, approval, child and open ask, and
// an issue's route roster. They are open to every signed-in caller, as those reads are.

// issueSummary is GET /api/v1/issues/{key}/summary: the issue's key, project, title and status,
// and its documents and files in the order the full read lists its artifacts, deleted documents
// and files (model.ArtifactLiveOf) and retired documents left out as the full read leaves them
// out, so an issue link and its documents' links share one read.
type issueSummary struct {
	Key       string                 `json:"key"`
	Project   string                 `json:"project"`
	Title     string                 `json:"title"`
	Status    string                 `json:"status"`
	Documents []issueSummaryDocument `json:"documents"`
}

// issueSummaryDocument is one artifact of an issue summary. LatestVersion is its greatest version
// number, null only for an artifact with no version, which no committed write leaves. Primary
// marks the issue's spec, which a reference to a block of the spec (`<issue>/spec#b-…`) names.
type issueSummaryDocument struct {
	ID            string `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	LatestVersion *int   `json:"latest_version"`
	Primary       bool   `json:"primary"`
}

// documentSummary is GET /api/v1/projects/{key}/artifacts/{slug}/summary: the project document
// the full read resolves that reference to, with its greatest version number.
type documentSummary struct {
	ID            string `json:"id"`
	Project       string `json:"project"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	LatestVersion *int   `json:"latest_version"`
}

// summaryLatestVersion is the select-list term an artifact summary reads its latest version
// through, over artifacts aliased a: one index probe of artifact_versions' (artifact_id, number)
// key per artifact, inside the summary's one query.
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
		from artifacts a where a.issue_key = $1 and `+model.ArtifactLiveOf("a")+`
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

// getProjectDocumentSummary answers GET /api/v1/projects/{key}/artifacts/{slug}/summary: the
// project document the full read resolves the reference to, read as the full read refuses it - a
// document its delete marked, and a file or an image whose newest version a delete took, is 410
// ARTIFACT_DELETED (artifactDeletedError, fileDeletedError), by its slug or its filename alike.
// The mark is read as every read of an artifact row reads it (model.ArtifactMarkOf).
func (s *server) getProjectDocumentSummary(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	ctx := r.Context()
	q := s.deps.Store.Pool
	read := func(predicate string, value string) (documentSummary, error) {
		var summary documentSummary
		var deletedAt *time.Time
		var deletedBy []byte
		err := q.QueryRow(ctx, `
			select a.id::text, coalesce(a.project_key, ''), a.slug, a.name, a.kind, `+summaryLatestVersion+`,
			       `+model.ArtifactMarkOf("a", "deleted_at")+`, `+model.ArtifactMarkOf("a", "deleted_by")+`
			from artifacts a where `+predicate, value).Scan(
			&summary.ID, &summary.Project, &summary.Slug, &summary.Name, &summary.Kind, &summary.LatestVersion,
			&deletedAt, &deletedBy,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return documentSummary{}, errorf(apicode.ArtifactNotFound, "artifact not found")
		}
		if err != nil {
			return documentSummary{}, err
		}
		deleted := model.Artifact{Slug: summary.Slug, Name: summary.Name, Kind: summary.Kind}
		if deleted.DeletedAt, deleted.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return documentSummary{}, err
		}
		if refusal := artifactDeletedError(deleted); refusal != nil {
			return documentSummary{}, refusal
		}
		if refusal := fileDeletedError(deleted); refusal != nil {
			return documentSummary{}, refusal
		}
		return summary, nil
	}
	summary, err := resolveDocumentReference(ctx, s, q, artifactTarget{Project: r.PathValue("key")}, r.PathValue("slug"),
		func(refKey string) (documentSummary, error) { return read(`a.ref_key = $1`, refKey) },
		func(id string) (documentSummary, error) { return read(`a.id = $1::uuid`, id) },
	)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, summary)
}
