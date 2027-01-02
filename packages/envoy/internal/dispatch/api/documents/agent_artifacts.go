package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) uploadAgentArtifact(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.UploadRecovery]) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.UploadArtifactFor(w, r, core.ArtifactTarget{Session: session}, recovery)
}

const agentOwnsFilesOnly = "an agent's conversation holds files and images; a document belongs to an issue or a project"
