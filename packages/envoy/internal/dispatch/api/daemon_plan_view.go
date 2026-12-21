package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) callerReadsDaemonPlan(r *http.Request, artifact model.Artifact) bool {
	if !documentPlays(artifact, model.ArtifactRolePlan) {
		return false
	}
	// A daemon can run a claim on an issue in another project. Its credential must prove its
	// own project's daemon session, not the issue's.
	project, ok := s.callerProject(r)
	return ok && s.callerIsProjectDaemon(r, project)
}

func (s *server) documentBlockPath(r *http.Request, artifact model.Artifact) (model.BlockPath, error) {
	read := s.deps.Docs.BlockPath
	if s.callerReadsDaemonPlan(r, artifact) {
		read = s.deps.Docs.DaemonPlanBlockPath
	}
	return read(r.Context(), artifact.ID, r.PathValue("block_id"))
}
