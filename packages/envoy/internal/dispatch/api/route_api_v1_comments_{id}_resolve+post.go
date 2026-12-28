package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var routePostV1CommentsIdResolve = declareRoute(routeDecl{
	Method:          http.MethodPost,
	Pattern:         "/api/v1/comments/{id}/resolve",
	Caller:          callerRule{Kind: callerSignedIn},
	Sight:           sightPath,
	Description:     "Resolve a comment thread.",
	Handler:         (*server).resolveComment,
	Reread:          (*server).rereadComment,
	Successor:       successorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass:      scopeProject,
	Delegation:      delegationResolve,
	DelegationState: "resolved",
	ID:              &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	HidesRow:        missingRowV1,
	Shape:           routeShape{Status: http.StatusOK, Response: displaymodel.ShapedComment{}, Request: actorInput{}, OptionalRequest: true},
})
