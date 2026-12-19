package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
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
// and its documents and files in the order the full read lists its artifacts, a deleted or
// retired document left out as the full read leaves it out, so an issue link and its documents'
// links share one read.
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
	summaries, err := s.loadIssueSummariesByKey(r.Context(), []string{r.PathValue("key")})
	if err == nil && len(summaries) == 0 {
		err = pgx.ErrNoRows
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, summaries[0])
}

// loadIssueSummariesByKey is the read behind GET /api/v1/issues/{key}/summary: the summary of each
// issue keys names, in the order of keys, a key no issue holds left out. getIssueSummary reads its
// one key through it and answers pgx.ErrNoRows where it answers none, and a landing's cited part
// reads every issue its texts cite through it at once (landingCited), so the route and the landing
// answer one loader's summary. Whatever the number of keys, it reads the issues in one statement
// and their artifacts in one more, which it skips where no key names an issue.
func (s *server) loadIssueSummariesByKey(ctx context.Context, keys []string) ([]issueSummary, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select key, project_key, title, status from issues where key = any($1)
	`, keys)
	if err != nil {
		return nil, err
	}
	// Each issue sits at its key's place in keys, which the read compares by equality; a place no
	// issue holds keeps the zero summary, whose key is empty.
	at := make(map[string]int, len(keys))
	for index, key := range keys {
		at[key] = index
	}
	summaries := make([]issueSummary, len(keys))
	found := 0
	var summary issueSummary
	if _, err := pgx.ForEachRow(rows, []any{&summary.Key, &summary.Project, &summary.Title, &summary.Status}, func() error {
		summary.Documents = []issueSummaryDocument{}
		summaries[at[summary.Key]] = summary
		found++
		return nil
	}); err != nil || found == 0 {
		return nil, err
	}
	rows, err = s.deps.Store.Pool.Query(ctx, `
		select a.issue_key, a.id::text, a.slug, a.name, a.kind, `+summaryLatestVersion+`, a.is_primary
		from artifacts a where a.issue_key = any($1)
		  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
		  and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id) order by a.created_at, a.id
	`, keys)
	if err != nil {
		return nil, err
	}
	// Each artifact joins its issue's documents in the read's order, so each issue's documents keep
	// the order a read of that issue alone gives them. Scanning allocates the latest version anew
	// for each row, so no two documents share it.
	var issueKey string
	var document issueSummaryDocument
	if _, err := pgx.ForEachRow(rows, []any{
		&issueKey, &document.ID, &document.Slug, &document.Name, &document.Kind, &document.LatestVersion, &document.Primary,
	}, func() error {
		owner := &summaries[at[issueKey]]
		owner.Documents = append(owner.Documents, document)
		return nil
	}); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(summaries, func(summary issueSummary) bool { return summary.Key == "" }), nil
}

// getProjectDocumentSummary answers GET /api/v1/projects/{key}/artifacts/{slug}/summary: the
// project document the full read resolves the reference to, read as the full read refuses it - a
// document its delete marked is 410 ARTIFACT_DELETED (artifactDeletedError), by its slug or its
// filename alike.
func (s *server) getProjectDocumentSummary(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	summary, err := s.loadDocumentSummary(r.Context(), r.PathValue("key"), r.PathValue("slug"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, summary)
}

// loadDocumentSummary is the read behind GET /api/v1/projects/{key}/artifacts/{slug}/summary: the
// project document project's slug names, by the rules the full read resolves that reference by
// (resolveDocumentReference), and its refusals: 404 ARTIFACT_NOT_FOUND for a slug that names
// nothing, 400 ARTIFACT_REFERENCE_AMBIGUOUS for a filename two documents share, 410
// ARTIFACT_DELETED for a document its delete marked.
// getProjectDocumentSummary answers it, and a landing carries it for each project document its
// texts cite (landingCited).
func (s *server) loadDocumentSummary(ctx context.Context, project, slug string) (documentSummary, error) {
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
		deleted := model.Artifact{Slug: summary.Slug, Name: summary.Name}
		if deleted.DeletedAt, deleted.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return documentSummary{}, err
		}
		if refusal := artifactDeletedError(deleted); refusal != nil {
			return documentSummary{}, refusal
		}
		return summary, nil
	}
	target := artifactTarget{Project: project}
	return resolveDocumentReference(ctx, s, q, target, slug,
		func(slug string) (documentSummary, error) {
			where, args := target.atSlug(slug)
			return read(where, args...)
		},
		func(id string) (documentSummary, error) { return read(`a.id = $1::uuid`, id) },
	)
}
