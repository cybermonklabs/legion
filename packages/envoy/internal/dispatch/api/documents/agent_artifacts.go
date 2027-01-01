package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

const (
	agentArtifactsSQL = `select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + ` where session_id = $1
		order by created_at desc, id desc limit $2`
)

const agentArtifactsListMax = 100

func (s *Server) uploadAgentArtifact(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.UploadRecovery]) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.UploadArtifactFor(w, r, core.ArtifactTarget{Session: session}, recovery)
}

func (s *Server) listAgentArtifacts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reads, err := s.ReadsRow(r.Context(), routing.ProjectPathSession, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !reads {
		routing.WriteJSON(w, http.StatusOK, []documentkit.ArtifactRead{})
		return
	}
	s.WriteArtifactList(w, r, agentArtifactsSQL, session, agentArtifactsListMax)
}

const agentOwnsFilesOnly = "an agent's conversation holds files and images; a document belongs to an issue or a project"
