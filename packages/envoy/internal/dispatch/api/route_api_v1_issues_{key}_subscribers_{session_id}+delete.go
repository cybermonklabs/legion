package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodDelete,
	Pattern: "/api/v1/issues/{key}/subscribers/{session_id}",
	Auth:    authAny,
	Sight:   sightPath,
	Description: "Where the native removal step is on, a path session id outside catch-up's shared request bounds (over 1,905 bytes, invalid UTF-8 or a control character) answers 400 before any removal event, unproven-removal time or removal RPC. With the step off, the legacy answers are unchanged. " +
		"Unsubscribe a session from an issue: a session removes its own subscription with no scope, a bearer that proves no session naming itself in actor, and removing another session's needs the person scope (403 OAUTH_SCOPE_REQUIRED). Where the native removal step is on, a credential that proves no session and holds no person scope is refused 403 OAUTH_SCOPE_REQUIRED, so only the session's own broker-issued credential or a person removes it. Such a credential whose actor names a session records the time of its kind's last removal, at either value of the step, and where that time cannot be stored the DELETE answers 503 ENVOY_UNAVAILABLE and removes nothing. Where the step is on, the removal completes only once catch-up has also removed the topics from the session's native contexts: until then it answers 503 ENVOY_UNAVAILABLE with Retry-After, the removal stays pending and Dispatch's sweep finishes it, catch-up's final refusal answers 502 ENVOY_UNSUBSCRIBE_FAILED, and a session with no legacy follow of the issue still has catch-up asked, answering 404 SUBSCRIBER_NOT_FOUND where catch-up found none. An issue whose project the caller cannot see answers 404 ISSUE_NOT_FOUND before the Envoy listener is asked. A missing issue also answers 404 ISSUE_NOT_FOUND, but on a deployment with no private project, a full member removing as a person can reach the listener and receive 404 SUBSCRIBER_NOT_FOUND. For a project-scoped broker token, the project check instead returns 403 PROJECT_SCOPE for a missing issue or a project the token cannot access. The person scope permits removing another session's subscription; it does not grant access to the issue.",
	Handler:    (*server).unsubscribeIssueSession,
	Successor:  successorIs(http.MethodDelete, "/issues/{key}/subscribers/{session_id}"),
	WriteClass: scopeProject,
	Shape:      routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
