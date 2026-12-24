package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type rebuildArtifactInput struct {
	Markdown    *string `json:"markdown"`
	DeleteCount *int64  `json:"delete_count" minimum:"0" description:"The document's count of deletes (the delete_count its text read answers) the supplied markdown was made at; absent is 0. Supplied markdown made at another count is refused 409 and stores nothing. A rebuild from the latest saved version stores no caller's text and is not judged by it."`
}

func (s *server) rebuildArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input rebuildArtifactInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.rebuildDocument(w, r, actor, input)
}

func (s *server) rebuildDocument(w http.ResponseWriter, r *http.Request, actor model.Actor, input rebuildArtifactInput) {
	prelock := func(ctx context.Context) {
		artifact, err := s.loadArtifactForRequest(ctx, s.deps.Store.Pool, r)
		if err == nil {
			s.deps.Docs.SpellRebuildBeforeLock(ctx, artifact.ID, input.Markdown)
		}
	}
	s.spellingTries(w, r, prelock, func(w http.ResponseWriter, r *http.Request) {
		s.rebuildDocumentInTry(w, r, actor, input)
	})
}

// rebuildDocumentInTry is rebuildDocument's transaction, which a rebuild whose tree changed under
// its owner lock runs again (spellingTries).
func (s *server) rebuildDocumentInTry(w http.ResponseWriter, r *http.Request, actor model.Actor, input rebuildArtifactInput) {
	artifact, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	s.pauseContentWrite(r.Context(), artifact.ID)
	if input.Markdown != nil {
		r = s.withDocumentWriter(r)
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	report, written, err := s.deps.Docs.RebuildDocument(documentCtx, artifact.ID, input.Markdown, actor, documentPrecondition(nil, input.DeleteCount))
	if errors.Is(err, docs.ErrDocumentLive) {
		writeError(w, r, apicode.DocumentLive, err.Error())
		return
	}
	if errors.Is(err, docs.ErrDocumentLoads) {
		writeError(w, r, apicode.DocumentLoads, err.Error())
		return
	}
	if errors.Is(err, docs.ErrDocumentDeleted) {
		if refusal := refuseDeletedUnderOwnerLock(r.Context(), tx, artifact.ID); refusal != nil {
			err = refusal
		}
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var published []*model.Event
	if written.Wrote {
		event, err := s.commitArtifactVersionEvent(ledger, ownerForArtifact(artifact), actor, artifact.ID, artifact.Name, written, nil)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		published = append(published, event)
	}
	if err := ledger.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), appendedEvents(published...)...)
	WriteJSON(w, http.StatusOK, report)
}

func (s *server) injectArtifactSchemaFailure(w http.ResponseWriter, r *http.Request) {
	s.injectArtifactForTest(w, r, s.deps.Docs.InjectSchemaInvalidForTest)
}

func (s *server) injectArtifactNewerContent(w http.ResponseWriter, r *http.Request) {
	s.injectArtifactForTest(w, r, s.deps.Docs.InjectUnknownElementForTest)
}

func (s *server) injectArtifactEmptiedTask(w http.ResponseWriter, r *http.Request) {
	s.injectArtifactForTest(w, r, s.deps.Docs.InjectEmptiedTaskForTest)
}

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
