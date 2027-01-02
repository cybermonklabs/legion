package documents

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// DocumentSubject is the subject on which the events of a document of a project go out.
func DocumentSubject(project, slug string) conversationkit.EventSubject {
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
	subscribers, err := s.DocumentSubscribers(r.Context(), w, artifact)
	if err != nil {
		s.WriteEnvoyError(w, r, err)
	}
	return subscribers, err == nil
}

// DocumentSubscribers lists the sessions whose programs subscribe to a document of a project, and that the request's
// caller may see.
func (s *Server) DocumentSubscribers(ctx context.Context, w http.ResponseWriter, artifact model.Artifact) ([]conversationkit.Subscriber, error) {
	after, subscribers, err := conversationkit.Of(s.Server).OwnerSubscribers(ctx, w, core.DocumentOwner(artifact.ID), DocumentSubject(artifact.Project, artifact.Slug))
	if err == nil && after != ctx {
		err = (&apiaccess.Server{Server: s.Server}).RefuseUnseenRow(after, routing.ProjectPathArtifact, core.StepPath{"id": artifact.ID})
	}
	return subscribers, err
}

func (s *Server) requireProjectDocument(w http.ResponseWriter, r *http.Request, artifact model.Artifact) bool {
	if err := core.RefuseNoProjectDocument(core.RequestAPIVersion(r), artifact); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}
