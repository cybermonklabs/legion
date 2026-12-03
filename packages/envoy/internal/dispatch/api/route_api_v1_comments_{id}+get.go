package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/comments/{id}",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerActorFacts, store.OwnerAsOfShadows, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerLookupCommentRewriteAfter, store.OwnerLookupCommentStateAt, store.OwnerReferenceRows, store.OwnerSessionProject},
	Description: "Read one comment with its thread.",
	Handler:     (*server).getComment,
	Successor:   successorIs(http.MethodGet, "/comments/{id}"),
	// The read answers writeHandlerError's NOT_FOUND for a comment id no row holds.
	ID:    &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the comment and its thread as they stood at the cut. " + asOfDeletedCommentAtACut, WriteNote: "The comment's anchor block is read through the document service. " + docsCompactionNote},
	Shape: routeShape{Status: http.StatusOK, Response: commentRead{}, Params: asOfQuery{}},
})
