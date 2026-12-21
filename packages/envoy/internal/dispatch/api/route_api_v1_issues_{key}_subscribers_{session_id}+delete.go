package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/issues/{key}/subscribers/{session_id}",
	Auth:        authAny,
	Description: "Unsubscribe a session from an issue: a session removes its own subscription with no scope, a bearer that proves no session naming itself in actor, and removing another session's needs the person scope (403 OAUTH_SCOPE_REQUIRED). Where the native removal step is on, a credential that proves no session and holds no person scope is refused 403 OAUTH_SCOPE_REQUIRED, so only the session's own broker-issued credential or a person removes it. Such a credential whose actor names a session records the time of its kind's last removal, at either value of the step, and where that time cannot be stored the DELETE answers 503 ENVOY_UNAVAILABLE and removes nothing. To a caller that removes without the person scope, an issue that does not exist, or is of a project the caller does not see, is 404 ISSUE_NOT_FOUND, answered before any refusal the handler makes and before the Envoy listener is asked. A person at a browser and a credential holding the person scope remove a subscription whatever projects their credential lists.",
	Handler:     (*server).unsubscribeIssueSession,
	Successor:   successorIs(http.MethodDelete, "/issues/{key}/subscribers/{session_id}"),
	WriteClass:  scopeProject,
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
