package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// rebuildArtifactInput is the body of POST /api/v1/artifacts/{id}/rebuild and of POST
// /api/v2/artifacts/{id}/rebuilds (rebuildArtifactV2).
type rebuildArtifactInput struct {
	Markdown *string `json:"markdown"`
}

// rebuildArtifact discards only a history ygo cannot load and replaces it with one seed update
// from the latest saved markdown, or supplied markdown. It needs the person scope (its route's OAuthScopes)
// because a rebuild intentionally deletes durable history, so only a credential acting as its
// person may ask for one; a document that loads is refused unchanged. The rebuild,
// the version supplied markdown writes, its artifact.version event and the move of the open
// approval request to that version commit in one transaction, so no refusal or failure leaves a
// changed document without them. A closed issue's document is rebuilt with the close's ask states
// written into its seed (docs.Service.RebuildDocument), so a block whose ask the close withdrew
// reads resolved once the rebuild commits, not open as the latest version saved it.
//
// Three kinds of write may rebuild without a person: an upload of a whole document or an edit whose
// live state would pass the decode cap (docs.Service.ReplaceText and ApplyOps, rebuildUpload),
// under any credential that may upload or edit, and the decisions step's own writes (docs'
// applyDecisionsStep), through the same rebuild. Without it, a document rewritten many times
// refuses its next version because of the items its earlier versions deleted, whatever its size.
// That rebuild deletes no word the write keeps, keeps every saved version, block id, anchor and
// margin record, and is refused in the cases holdRoomForRebuild names, where a room of the document
// may be open; that function also names the cases it does not cover. It runs with no person asking
// for it. That rests on an assumption, not on a person's answer: a document that refuses its next
// version because of its own history is taken as a bug the rebuild fixes.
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

// rebuildDocument rebuilds the document the path names for actor, as input asks, once the route
// has read its body: the work of POST /api/v1/artifacts/{id}/rebuild (rebuildArtifact) and POST
// /api/v2/artifacts/{id}/rebuilds (rebuildArtifactV2). It answers the rebuild's report 200.
func (s *server) rebuildDocument(w http.ResponseWriter, r *http.Request, actor model.Actor, input rebuildArtifactInput) {
	if err := s.retryingSpecTerms(r.Context(), func(ctx context.Context) error {
		return s.rebuildDocumentIn(w, r.WithContext(ctx), actor, input)
	}); err != nil {
		s.writeRebuildError(w, r, err)
	}
}

// rebuildDocumentIn is one rebuild attempt. It answers the request, or, where the carry of the
// document's approval found the lock of its root's list of terms held (documentWriteRetry),
// returns that error without answering once its preparation, ledger and transaction have been
// released, for retryingSpecTerms to wait for the lock and run it again.
func (s *server) rebuildDocumentIn(w http.ResponseWriter, r *http.Request, actor model.Actor, input rebuildArtifactInput) (retry error) {
	artifact, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	if input.Markdown != nil {
		r = s.withDocumentWriter(r)
	}
	// The refusals that take no lock, among them the load of the history, come first
	// (docs.PrepareRebuild); then the document's owner, waited for before the transaction begins,
	// as the rebuild takes it after the load.
	prepared, err := s.deps.Docs.PrepareRebuild(r.Context(), artifact.ID)
	if err != nil {
		s.writeRebuildError(w, r, err)
		return
	}
	defer prepared.Release()
	tx, err := s.beginHolding(r.Context(), ownerForArtifact(artifact).hold())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.deps.Docs.Join(prepared.Context(r.Context()), tx)
	defer ledger.Discard()
	report, written, err := s.deps.Docs.RebuildDocument(documentCtx, artifact.ID, input.Markdown, actor)
	if err != nil {
		if documentWriteRetry(err) {
			return err
		}
		s.writeRebuildError(w, r, err)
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
		return s.documentWriteError(w, r, err)
	}
	s.publish(r.Context(), appendedEvents(published...)...)
	WriteJSON(w, http.StatusOK, report)
	return nil
}

// writeRebuildError answers a refused or failed rebuild: 409 DOCUMENT_LIVE for a room that may
// serve the document, 409 DOCUMENT_LOADS for a history that loads, and otherwise as every
// handler's error.
func (s *server) writeRebuildError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, docs.ErrDocumentLive):
		writeError(w, r, apicode.DocumentLive, err.Error())
	case errors.Is(err, docs.ErrDocumentLoads):
		writeError(w, r, apicode.DocumentLoads, err.Error())
	default:
		s.writeHandlerError(w, r, err)
	}
}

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
