package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/issues/{key}/subscribers/{session_id}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Unsubscribe a session from an issue. A session may remove its own subscription. A bearer without a proved session names it in actor. Removing another session's subscription requires the person scope (403 OAUTH_SCOPE_REQUIRED). A session without a matching subscription or a proved registration the caller can reach is 404 SUBSCRIBER_NOT_FOUND. A hidden issue is 404 ISSUE_NOT_FOUND. A missing issue is also 404 ISSUE_NOT_FOUND, except that a full member removing as a person on a deployment with no private projects may receive 404 SUBSCRIBER_NOT_FOUND. A project-scoped broker token receives 403 PROJECT_SCOPE for a missing issue or a project it cannot access.",
	Handler:     (*server).unsubscribeIssueSession,
	Successor:   successorIs(http.MethodDelete, "/issues/{key}/subscribers/{session_id}"),
	WriteClass:  scopeProject,
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
