package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/_test/suggestion-mark",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Test hook: {mark_id, quote} writes an insert suggestion mark of the caller's over the one match of quote in the document, as a browser's editor in suggestion mode writes one, so a test can anchor an insert suggestion on it and reject it; 204, 400 INVALID_JSON for a quote the document does not hold once.",
	Handler:     (*server).writeInsertSuggestionMark,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: suggestionMarkInput{}},
})

// suggestionMarkInput is the body of POST /api/v1/artifacts/{id}/_test/suggestion-mark and of POST
// /api/v2/_test/artifacts/{id}/suggestion-mark.
type suggestionMarkInput struct {
	MarkID string `json:"mark_id" required:"true"`
	Quote  string `json:"quote" required:"true"`
}

// writeInsertSuggestionMark is POST /api/v1/artifacts/{id}/_test/suggestion-mark: only an editor in
// suggestion mode writes an insert suggestion's mark, around the words it typed, and Dispatch's web
// turns no such mode on, so a browser test that rejects an insert, whose reject takes those words
// out of the document, needs a route that writes one. It marks the one match of quote in the
// document's live tree with a proofSuggestion mark of kind insert by the caller, in a transaction
// joined to the document service that commits it before the answer, as a browser's mark is stored
// before the comment that anchors on it (mark_id) verifies it. The words stay as the document holds
// them: the mark is all it writes. The document is resolved before the body is read, so an id
// nothing carries answers 404 ARTIFACT_NOT_FOUND whatever the body holds, as every route that
// resolves an id does.
func (s *server) writeInsertSuggestionMark(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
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
	var input suggestionMarkInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if strings.TrimSpace(input.MarkID) == "" || input.Quote == "" {
		writeError(w, r, apicode.InvalidJSON, "mark_id and quote are required")
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	_, err = s.deps.Docs.MarkQuote(documentCtx, artifact.ID, docs.MarkSpec{
		Kind:  docs.MarkSuggestion,
		ID:    input.MarkID,
		By:    actor,
		Attrs: &pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{ID: pmdoc.Some(input.MarkID), By: pmdoc.Some(docs.ActorRef(actor)), Kind: pmdoc.Some("insert")}},
	}, input.Quote, nil)
	var ambiguous *pmdoc.ErrTargetAmbiguous
	if errors.Is(err, pmdoc.ErrTargetNotFound) || errors.As(err, &ambiguous) {
		writeError(w, r, apicode.InvalidJSON, "quote: "+err.Error())
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
