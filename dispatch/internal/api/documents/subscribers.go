package documents

import (
	"net/http"

	apiaccess "github.com/cybermonklabs/legion/dispatch/internal/api/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/conversationkit"
	"github.com/cybermonklabs/legion/internal/contracts"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

func documentSubject(project, slug string) conversationkit.EventSubject {
	return func(typ string) string { return contracts.DispatchDocumentSubject(project, slug, typ) }
}

func (s *Server) listArtifactSubscribers(w http.ResponseWriter, r *http.Request) {
	if subscribers, ok := s.documentSubscribers(w, r); ok {
		routing.WriteJSON(w, http.StatusOK, subscribers)
	}
}

func (s *Server) documentSubscribers(w http.ResponseWriter, r *http.Request) ([]conversationkit.Subscriber, bool) {
	artifact, ok := s.PathDocument(w, r)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return nil, false
	}
	after, subscribers, ok := conversationkit.Of(s.Server).OwnerSubscribersForAPI(w, r, core.DocumentOwner(artifact.ID), documentSubject(artifact.Project, artifact.Slug))
	if ok && after != r.Context() {
		ok = (&apiaccess.Server{Server: s.Server}).RequireSeenRow(w, r.WithContext(after), routing.ProjectPathArtifact)
	}
	return subscribers, ok
}

func (s *Server) requireProjectDocument(w http.ResponseWriter, r *http.Request, artifact model.Artifact) bool {
	if err := core.RefuseNoProjectDocument(core.RequestAPIVersion(r), artifact); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}
