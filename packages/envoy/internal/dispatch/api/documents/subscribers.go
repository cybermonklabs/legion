package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func documentSubject(project, slug string) conversationkit.EventSubject {
	return func(typ string) string { return contracts.DispatchDocumentSubject(project, slug, typ) }
}

func (s *Server) listArtifactSubscribers(w http.ResponseWriter, r *http.Request) {
	if subscribers, incomplete, ok := s.documentSubscribers(w, r); ok {
		conversationkit.Of(s.Server).WriteWholeSubscribers(w, r, subscribers, incomplete)
	}
}

func (s *Server) documentSubscribers(w http.ResponseWriter, r *http.Request) (subscribers []conversationkit.Subscriber, incomplete, ok bool) {
	artifact, ok := s.PathDocument(w, r)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return nil, false, false
	}
	after, subscribers, incomplete, ok := conversationkit.Of(s.Server).OwnerSubscribersForAPI(w, r, core.DocumentOwner(artifact.ID), documentSubject(artifact.Project, artifact.Slug))
	if ok && after != r.Context() {
		ok = (&apiaccess.Server{Server: s.Server}).RequireSeenRow(w, r.WithContext(after), routing.ProjectPathArtifact)
	}
	return subscribers, incomplete, ok
}

func (s *Server) requireProjectDocument(w http.ResponseWriter, r *http.Request, artifact model.Artifact) bool {
	if err := core.RefuseNoProjectDocument(core.RequestAPIVersion(r), artifact); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}
