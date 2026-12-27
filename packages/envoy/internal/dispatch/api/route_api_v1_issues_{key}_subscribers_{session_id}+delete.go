package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/issues/{key}/subscribers/{session_id}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Ask a session's own program to end the session's subscription to an issue: a session removes its own subscription with no scope, a bearer that proves no session naming itself in actor, and removing another session's needs the person scope (403 OAUTH_SCOPE_REQUIRED). It is a request, answered 202 with the write's recipients in write_recipients: one subscription.remove_requested without pending: true is appended on the issue, and it stays open until the program's report, subscription.removed with reported: true. A page that names its build and not the capability unsubscribe-request is refused with 409 EARLIER_PAGE_REFUSED. An issue whose project the caller cannot see answers 404 ISSUE_NOT_FOUND before the Envoy listener is asked. A missing issue also answers 404 ISSUE_NOT_FOUND, but on a deployment with no private project, a full member removing as a person can reach the listener and receive 404 SUBSCRIBER_NOT_FOUND. For a project-scoped broker token, the project check instead returns 403 PROJECT_SCOPE for a missing issue or a project the token cannot access. The person scope permits removing another session's subscription; it does not grant access to the issue.",
	Handler:     (*server).unsubscribeIssueSession,
	Successor:   successorIs(http.MethodDelete, "/issues/{key}/subscribers/{session_id}"),
	WriteClass:  scopeProject,
	Shape:       routeShape{Status: http.StatusAccepted, Response: unsubscribeAnswer{}, Request: actorInput{}, OptionalRequest: true},
})
