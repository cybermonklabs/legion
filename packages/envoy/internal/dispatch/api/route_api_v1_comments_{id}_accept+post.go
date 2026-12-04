package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/comments/{id}/accept",
	Auth:    authAny,
	Description: "Accept a suggestion, applying its replacement." +
		" Accept applies the replacement of an anchored suggestion. An accept returns 413 CAP_EXCEEDED if it " +
		routeDescriptionNumbers.Sprintf("makes the stored Markdown larger than before and larger than %d MiB, or heavier than before and "+
			"heavier than %d weighted elements. The suggestion stays open. If a concurrent browser deletion ",
			pmdoc.MaxDocumentBytes>>20, pmdoc.MaxDocumentElements) +
		"removes the change before version rendering, the accept returns 409 EDIT_LOST_TO_CONCURRENT_CHANGE " +
		"and leaves the suggestion open. If it removes the change after rendering but before the version " +
		"reaches the room, the accept stands and returns 200 with lost: true.",
	Handler:     (*server).acceptComment,
	Successor:   successorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Shape:       routeShape{Status: http.StatusOK, Response: acceptedComment{}, Request: actorInput{}, OptionalRequest: true},
})
