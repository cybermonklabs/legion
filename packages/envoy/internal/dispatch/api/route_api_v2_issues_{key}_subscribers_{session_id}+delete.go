package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/issues/{key}/subscribers/{session_id}", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Ask a session's own program to end the session's subscription to an issue: a session removes its " +
			"own subscription with no scope, a bearer that proves no session naming itself in actor, and removing " +
			"another session's needs the person scope, 403 OAUTH_SCOPE_REQUIRED. It is a request: one " +
			"subscription.remove_requested without pending: true is appended on the issue, the topics scoped to this " +
			"issue alone are then removed from the session's Envoy interests, and the answer is 202 with the write's " +
			"recipients in write_recipients, also " +
			"where Envoy does not take that change. The request stays open until the program reports it, which appends " +
			"subscription.removed with reported: true. Each call is a request of its own, also while another is open. " +
			"For a session with no open request on the issue: 409 NOT_REMOVABLE where only a broader topic matches, 404 " +
			"SUBSCRIBER_NOT_FOUND for a session that is not subscribed, 503 ENVOY_UNAVAILABLE. 409 EARLIER_PAGE_REFUSED " +
			"for a page that names its build and not the capability unsubscribe-request. Each refusal writes nothing. " +
			"An issue that does not exist or whose project the caller cannot see answers 404 " +
			"ISSUE_NOT_FOUND, before the Envoy listener is asked. For a project-scoped broker token, the project " +
			"check instead returns 403 PROJECT_SCOPE for a missing issue or a project the token cannot access. " +
			"The person scope permits removing another session's subscription; it does not grant access to the issue.",
		Handler:  s.unsubscribeIssueSessionV2,
		Resource: "subscribers", Kind: kindItem, Key: "{session_id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusAccepted, Response: unsubscribeAnswer{}},
		Scope: scopeProject, ProjectOf: projectPathIssue, SessionPath: "session_id",
		Refusals: unsubscribeRefusals(undeclaredKeyRefusal, issueMissingRefusal, unsubscribeOfAnotherSessionRefusal),
	}
})
