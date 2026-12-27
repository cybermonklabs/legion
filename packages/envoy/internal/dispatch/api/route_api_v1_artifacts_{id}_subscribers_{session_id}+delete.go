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
	Description: "Ask a session's own program to end the session's subscription to a document: a session removes its own subscription with no scope, a bearer that proves no session naming itself in actor, and removing another session's needs the person scope (403 OAUTH_SCOPE_REQUIRED). It is a request, answered 202 with the write's recipients in write_recipients: one subscription.remove_requested without pending: true is appended on the document, and it stays open until the program's report, subscription.removed with reported: true. A page that names its build and not the capability unsubscribe-request is refused with 409 EARLIER_PAGE_REFUSED. A document that does not exist is 404 ARTIFACT_NOT_FOUND, and a document of a project the caller does not see, whatever scopes its credential holds, is answered exactly as one that does not exist, and the Envoy listener is not asked.",
	Handler:     (*server).unsubscribeArtifactSession,
	Successor:   successorIs(http.MethodDelete, "/artifacts/{id}/subscribers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:       routeShape{Status: http.StatusAccepted, Response: unsubscribeAnswer{}, Request: actorInput{}, OptionalRequest: true},
})
