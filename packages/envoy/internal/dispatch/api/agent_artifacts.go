package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func agentArtifactsSQL(shown string) string {
	return `select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + ` where session_id = $1` + shown + `
		order by created_at desc, id desc limit $2`
}

const agentArtifactsListMax = 100

func (s *server) uploadAgentArtifact(w http.ResponseWriter, r *http.Request) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.UploadArtifactFor(w, r, core.ArtifactTarget{Session: session})
}

func (s *server) listAgentArtifacts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	shown, args, err := core.ConversationFilesSQL(r.Context(), s.Deps.Store.Pool, session, "artifacts.id", session, agentArtifactsListMax)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteArtifactList(w, r, agentArtifactsSQL(shown), args...)
}
