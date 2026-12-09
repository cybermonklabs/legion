package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/comments/{id}",
	Auth:        authAny,
	Description: "Read one comment with its thread. An anchored comment's anchor carries block_deleted: true where the block its anchor names is gone from its document's blocks as the block index last stated them, false otherwise and for an anchor that names no block. " + replyWindowDescription(),
	Handler:     (*server).getComment,
	Successor:   successorIs(http.MethodGet, "/comments/{id}"),
	// The read answers writeHandlerError's NOT_FOUND for a comment id no row holds.
	ID:    &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the comment and its thread as they stood at the cut, and leaves out the anchor's block_deleted, which the block index states for the present only. " + asOfDeletedCommentAtACut + " " + asOfReplyWindowAtACut, WriteNote: "The comment's anchor block is read through the document service. " + docsCompactionNote},
	Shape: routeShape{Status: http.StatusOK, Response: commentRead{}, Params: threadReadQuery{}},
})
