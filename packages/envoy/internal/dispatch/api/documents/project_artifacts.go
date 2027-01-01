package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func (s *Server) listProjectArtifacts(w http.ResponseWriter, r *http.Request) {
	includeDeleted, ok := IncludeDeletedQuery(w, r)
	if !ok {
		return
	}
	unlinked := r.URL.Query().Get("unlinked") == "true"
	var shape core.ReadShape
	shape.Flag("include_deleted", includeDeleted)
	shape.Given("unlinked", unlinked)
	core.NoteReadShape(r.Context(), shape)
	project := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, project); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + `
		where project_key = $1 and not is_primary and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)`
	if unlinked {
		query += ` and issue_key is null and session_id is null`
	}
	if !includeDeleted {
		query += ` and artifact_deletions.deleted_at is null`
	}
	query += ` order by created_at, id`
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		s.WriteArtifactList(w, r, query, project)
		return
	}
	s.streamProjectArtifacts(w, r, query, project)
}

func (s *Server) uploadProjectArtifact(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.UploadRecovery]) {
	s.UploadArtifactFor(w, r, core.ArtifactTarget{Project: r.PathValue("key")}, recovery)
}
