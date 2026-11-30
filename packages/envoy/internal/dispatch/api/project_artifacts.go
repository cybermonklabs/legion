package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// listProjectArtifacts answers GET /api/v1/projects/{key}/artifacts: the project's artifacts and
// its issues' but their specs, the project's own alone where the request asks unlinked=true, and
// a deleted document left out unless it asks include_deleted=true, which lists it with its mark.
// The two flags are read alike and together.
func (s *server) listProjectArtifacts(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	project := r.PathValue("key")
	if _, err := s.loadProject(r.Context(), s.deps.Store.Pool, project); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	unlinked := r.URL.Query().Get("unlinked") == "true"
	includeDeleted := r.URL.Query().Get("include_deleted") == "true"
	query := `
		select ` + docs.ArtifactColumns + `
		from artifacts
		where project_key = $1 and not is_primary`
	if unlinked {
		query += ` and issue_key is null`
	}
	if !includeDeleted {
		query += ` and deleted_at is null`
	}
	query += ` order by created_at, id`
	s.writeArtifactList(w, r, query, project)
}

func (s *server) uploadProjectArtifact(w http.ResponseWriter, r *http.Request) {
	s.uploadArtifactFor(w, r, artifactTarget{Project: r.PathValue("key")})
}
