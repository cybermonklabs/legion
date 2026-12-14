package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/issues/{key}/subscribers/{session_id}",
	Auth:        authAny,
	Description: "Unsubscribe a session from an issue: a session removes its own subscription with no scope, a bearer that proves no session naming itself in actor, and removing another session's needs the person scope (403 OAUTH_SCOPE_REQUIRED). When all projects are public, an unrestricted browser caller or credential holding the person scope has its removal actor resolved first. The handler then reads the issue's project without rejecting an absent issue. A browser body is ignored. For other callers on this path, malformed JSON is refused before the project read and any listener call. With no matching interest or pending removal, a missing issue answers 404 SUBSCRIBER_NOT_FOUND. An unconfigured listener answers 503 ENVOY_UNAVAILABLE. For every other caller or context, an absent issue or an issue of a hidden project answers 404 ISSUE_NOT_FOUND. This issue check precedes the handler's optional-body decoding, removal-actor resolution and every listener call.",
	Handler:     (*server).unsubscribeIssueSession,
	Successor:   successorIs(http.MethodDelete, "/issues/{key}/subscribers/{session_id}"),
	WriteClass:  scopeProject,
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
