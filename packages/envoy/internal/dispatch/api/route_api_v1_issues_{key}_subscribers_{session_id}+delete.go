package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/issues/{key}/subscribers/{session_id}",
	Auth:        authAny,
	Description: "Unsubscribe a session from an issue: a session removes its own subscription with no scope, a bearer that proves no session naming itself in actor, and removing another session's needs the person scope (403 OAUTH_SCOPE_REQUIRED). To every caller, a person at a browser and a credential holding the person scope among them, an issue that does not exist, or is of a project the caller does not see, is 404 ISSUE_NOT_FOUND, answered before any refusal the handler makes and before the Envoy listener is asked.",
	Handler:     (*server).unsubscribeIssueSession,
	Successor:   successorIs(http.MethodDelete, "/issues/{key}/subscribers/{session_id}"),
	WriteClass:  scopeProject,
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
