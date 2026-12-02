package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/comments/{id}/accept",
	Caller:      callerRule{Kind: callerPerson},
	Description: "Accept a suggestion, applying its replacement.",
	Handler:     (*server).acceptComment,
	Successor:   successorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusOK, Response: acceptedComment{}, Request: actorInput{}, OptionalRequest: true},
})
