package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodDelete,
	Pattern: "/api/v1/artifacts/{id}/subscribers/{session_id}",
	Auth:    authAny,
	Sight:   sightPath,
	Description: "Where the native removal step is on, a path session id outside catch-up's shared request bounds (over 1,905 bytes, invalid UTF-8 or a control character) answers 400 before any removal event, unproven-removal time or removal RPC. With the step off, the legacy answers are unchanged. " +
		"Unsubscribe a session from a document: a session removes its own subscription with no scope, a bearer that proves no session naming itself in actor, and removing another session's needs the person scope (403 OAUTH_SCOPE_REQUIRED). Where the native removal step is on, a credential that proves no session and holds no person scope is refused 403 OAUTH_SCOPE_REQUIRED, so only the session's own broker-issued credential or a person removes it. Such a credential whose actor names a session records the time of its kind's last removal, at either value of the step, and where that time cannot be stored the DELETE answers 503 ENVOY_UNAVAILABLE and removes nothing. Where the step is on, the removal completes only once catch-up has also removed the topics from the session's native contexts: until then it answers 503 ENVOY_UNAVAILABLE with Retry-After, the removal stays pending and Dispatch's sweep finishes it, catch-up's final refusal answers 502 ENVOY_UNSUBSCRIBE_FAILED, and a session with no legacy follow of the document still has catch-up asked, answering 404 SUBSCRIBER_NOT_FOUND where catch-up found none. A document that does not exist is 404 ARTIFACT_NOT_FOUND, and a document of a project the caller does not see, whatever scopes its credential holds, is answered exactly as one that does not exist, and the Envoy listener is not asked.",
	Handler:    (*server).unsubscribeArtifactSession,
	Successor:  successorIs(http.MethodDelete, "/artifacts/{id}/subscribers/{session_id}"),
	WriteClass: scopeProject,
	ID:         &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:      routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
