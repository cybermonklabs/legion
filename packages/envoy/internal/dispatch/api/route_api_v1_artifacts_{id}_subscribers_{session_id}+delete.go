package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/artifacts/{id}/subscribers/{session_id}",
	Auth:        authAny,
	Description: "Unsubscribe a session from a document: a session removes its own subscription with no scope, a bearer that proves no session naming itself in actor, and removing another session's needs the person scope (403 OAUTH_SCOPE_REQUIRED). Where the native removal step is on, a credential that proves no session and holds no person scope is refused 403 OAUTH_SCOPE_REQUIRED, so only the session's own broker-issued credential or a person removes it. Such a credential whose actor names a session records the time of its kind's last removal, at either value of the step, and where that time cannot be stored the DELETE answers 503 ENVOY_UNAVAILABLE and removes nothing. A document that does not exist is 404 ARTIFACT_NOT_FOUND, and a document of a project the caller does not see, whatever scopes its credential holds, is answered exactly as one that does not exist, and the Envoy listener is not asked.",
	Handler:     (*server).unsubscribeArtifactSession,
	Successor:   successorIs(http.MethodDelete, "/artifacts/{id}/subscribers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
