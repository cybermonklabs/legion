package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/issues/{key}/subscribers/{session_id}",
	Caller:      callerRule{Kind: callerSubscriptionRemover},
	Sight:       sightPath,
	Description: "Unsubscribe a session from an issue: a session removes its own subscription with no scope, a bearer that proves no session naming itself in actor, and removing another session's needs the person scope (403 OAUTH_SCOPE_REQUIRED). To a caller that removes without the person scope, an issue that does not exist, or is of a project the caller does not see, is 404 ISSUE_NOT_FOUND, answered before any refusal the handler makes and before the Envoy listener is asked. A person at a browser and a credential holding the person scope remove a subscription whatever projects their credential lists.",
	Handler:     (*server).unsubscribeIssueSession,
	Successor:   successorIs(http.MethodDelete, "/issues/{key}/subscribers/{session_id}"),
	WriteClass:  scopeProject,
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
