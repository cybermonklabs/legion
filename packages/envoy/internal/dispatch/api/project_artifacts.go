package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func (s *server) listProjectArtifacts(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	includeDeleted, ok := includeDeletedQuery(w, r)
	if !ok {
		return
	}
	unlinked := r.URL.Query().Get("unlinked") == "true"
	var shape readShape
	shape.flag("include_deleted", includeDeleted)
	shape.given("unlinked", unlinked)
	noteReadShape(r.Context(), shape)
	project := r.PathValue("key")
	if _, err := s.loadProject(r.Context(), s.deps.Store.Pool, project); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + `
		where project_key = $1 and not is_primary and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)`
	if unlinked {
		query += ` and issue_key is null`
	}
	if !includeDeleted {
		query += ` and artifact_deletions.deleted_at is null`
	}
	query += ` order by created_at, id`
	s.writeArtifactList(w, r, query, project)
}

func (s *server) uploadProjectArtifact(recovery recoveryHandle[uploadRecovery]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.uploadArtifactFor(w, r, artifactTarget{Project: r.PathValue("key")}, recovery)
	}
}
