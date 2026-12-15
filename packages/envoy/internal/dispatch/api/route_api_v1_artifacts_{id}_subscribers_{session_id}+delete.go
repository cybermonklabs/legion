package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/artifacts/{id}/subscribers/{session_id}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Unsubscribe a session from a document: a session removes its own subscription with no scope, a bearer that proves no session naming itself in actor, and removing another session's needs the person scope (403 OAUTH_SCOPE_REQUIRED). A document that does not exist is 404 ARTIFACT_NOT_FOUND, and so, to a caller that removes without the person scope, is a document of a project the caller does not see, answered before any refusal the handler makes and before the Envoy listener is asked. A person at a browser and a credential holding the person scope remove a subscription whatever projects their credential lists.",
	Handler:     (*server).unsubscribeArtifactSession,
	Successor:   successorIs(http.MethodDelete, "/artifacts/{id}/subscribers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
