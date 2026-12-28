package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/artifacts/{id}/subscribers/{session_id}",
	Caller:      callerRule{Kind: callerSubscriptionRemover},
	Sight:       sightPath,
	Description: "Unsubscribe a session from a document: a session removes its own subscription with no scope, a bearer that proves no session naming itself in actor, and removing another session's needs the person scope (403 OAUTH_SCOPE_REQUIRED), and a token, unlike a browser's sign-in, is refused a session a secrets-broker token proved last for another person (403 ACTOR_SESSION_MISMATCH). A document that does not exist is 404 ARTIFACT_NOT_FOUND, and a document of a project the caller does not see, whatever scopes its credential holds, is answered exactly as one that does not exist, and the Envoy listener is not asked.",
	Handler:     (*server).unsubscribeArtifactSession,
	GoingExempt: goingWriteNoToolYet,
	Successor:   successorIs(http.MethodDelete, "/artifacts/{id}/subscribers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
