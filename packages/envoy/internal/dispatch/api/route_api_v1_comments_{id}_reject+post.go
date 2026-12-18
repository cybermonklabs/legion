package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/comments/{id}/reject",
	Auth:    authAny,
	Description: "Reject a suggestion. The reject records the writer: a session names itself in actor where its credential proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - is that person and names nothing. A suggestion in a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing; in an issue's decisions document once it is retired it is 409 DECISIONS_ARE_NODES instead: a decision is a `decision` block in the spec." +
		" An optional precondition, as an edit's ({blocks: [{id, token}]} naming the blocks the suggestion spans, or " +
		"{document}), holds the reject to the tokens the caller read: one the live document no longer meets is 409 " +
		"PRECONDITION_FAILED and writes nothing, and a reject that sends one writes the document's next version in its " +
		"own request, so kept text it wrote again that a concurrent change removed first is 409 " +
		"EDIT_LOST_TO_CONCURRENT_CHANGE and writes nothing.",
	Handler:    (*server).rejectComment,
	Successor:  successorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass: scopeProject,
	ID:         &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape: routeShape{
		Status: http.StatusOK, Response: shapedComment{}, Request: rejectCommentInput{}, OptionalRequest: true,
		Refusals: []routeAnswer{
			{Status: http.StatusConflict, Body: editPreconditionError{}},
			{Status: http.StatusConflict, Body: editLostError{}},
		},
	},
})
