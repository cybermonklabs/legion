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
	Description: "Unsubscribe a session from a document. A session may remove its own subscription. A bearer without a proved session names it in actor. Removing another session's subscription requires the person scope (403 OAUTH_SCOPE_REQUIRED). A session without a matching subscription or a proved registration the caller can reach is 404 SUBSCRIBER_NOT_FOUND. A document that does not exist or whose project the caller cannot see is 404 ARTIFACT_NOT_FOUND.",
	Handler:     (*server).unsubscribeArtifactSession,
	Successor:   successorIs(http.MethodDelete, "/artifacts/{id}/subscribers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
