package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// listProjectArtifacts answers GET /api/v1/projects/{key}/artifacts: the project's artifacts and
// its issues' but their specs, the project's own alone where the request asks unlinked=true, and
// a deleted document left out unless it asks include_deleted=true, which lists it with its mark.
// An earlier page's list holds every deleted document too, each as it stood before the delete
// (earlierPageDocuments). The two flags may be given together. A value of include_deleted other
// than true or false is 400 INVALID_QUERY (includeDeletedQuery); unlinked is read as it always
// was, any value but true leaving the issues' artifacts in.
func (s *server) listProjectArtifacts(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	includeDeleted, ok := includeDeletedQuery(w, r)
	if !ok {
		return
	}
	project := r.PathValue("key")
	if _, err := s.loadProject(r.Context(), s.deps.Store.Pool, project); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	unlinked := r.URL.Query().Get("unlinked") == "true"
	// A retired document is in no list of its project's documents (docs.RetireDocument).
	query := `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + `
		where project_key = $1 and not is_primary and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)`
	if unlinked {
		query += ` and issue_key is null`
	}
	if !includeDeleted && !s.earlierPageDocuments(r.Context()) {
		query += ` and artifact_deletions.deleted_at is null`
	}
	query += ` order by created_at, id`
	s.writeArtifactList(w, r, query, project)
}

func (s *server) uploadProjectArtifact(w http.ResponseWriter, r *http.Request) {
	s.uploadArtifactFor(w, r, artifactTarget{Project: r.PathValue("key")})
}
