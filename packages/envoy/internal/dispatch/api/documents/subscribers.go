package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func documentSubject(project, slug string) conversationkit.EventSubject {
	return func(typ string) string { return contracts.DispatchDocumentSubject(project, slug, typ) }
}

func (s *Server) listArtifactSubscribers(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.PathDocument(w, r)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	subscribers, ok := conversationkit.Of(s.Server).OwnerSubscribersForAPI(w, r, core.DocumentOwner(artifact.ID), documentSubject(artifact.Project, artifact.Slug))
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusOK, subscribers)
}

func (s *Server) requireProjectDocument(w http.ResponseWriter, r *http.Request, artifact model.Artifact) bool {
	if err := core.RefuseNoProjectDocument(core.RequestAPIVersion(r), artifact); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}
