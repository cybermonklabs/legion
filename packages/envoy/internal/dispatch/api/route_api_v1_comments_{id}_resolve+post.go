package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:          http.MethodPost,
	Pattern:         "/api/v1/comments/{id}/resolve",
	Caller:          callerRule{Kind: callerSignedIn},
	Sight:           sightPath,
	Description:     "Resolve a comment thread.",
	Handler:         (*server).resolveComment,
	Successor:       successorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass:      scopeProject,
	Delegation:      delegationResolve,
	DelegationState: "resolved",
	ID:              &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:           routeShape{Status: http.StatusOK, Response: shapedComment{}, Request: actorInput{}, OptionalRequest: true},
})
