//go:build testhooks

package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func (s *server) injectArtifactSchemaFailure(w http.ResponseWriter, r *http.Request) {
	s.injectArtifactForTest(w, r, s.deps.Docs.InjectSchemaInvalidForTest)
}

// injectArtifactNewerContent appends to the document an element no build knows
// (docs.InjectUnknownElementForTest), so a browser test opens a document holding newer content.
func (s *server) injectArtifactNewerContent(w http.ResponseWriter, r *http.Request) {
	s.injectArtifactForTest(w, r, s.deps.Docs.InjectUnknownElementForTest)
}

// injectArtifactEmptiedTask appends to the document, with no editor, a task item whose first
// paragraph is empty and holds a list (docs.InjectEmptiedTaskForTest), so a browser test opens a
// document whose stored tree already holds one.
func (s *server) injectArtifactEmptiedTask(w http.ResponseWriter, r *http.Request) {
	s.injectArtifactForTest(w, r, s.deps.Docs.InjectEmptiedTaskForTest)
}

// injectArtifactForTest runs a docs test hook on the request's document and answers 204.
func (s *server) injectArtifactForTest(w http.ResponseWriter, r *http.Request, inject func(ctx context.Context, artifactID string) error) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	artifact, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	if err := inject(r.Context(), artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
