package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/issues/{key}/subscribers/{session_id}", Caller: callerRule{Kind: callerSubscriptionRemover}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Unsubscribe a session from an issue's topics: a session removes its own subscription with no " +
			"scope, a bearer that proves no session naming itself in actor, and removing another session's needs the " +
			"person scope, 403 OAUTH_SCOPE_REQUIRED, and a token, unlike a browser's sign-in, is refused a session a " +
			"secrets-broker token proved last for another person, 403 ACTOR_SESSION_MISMATCH. The topics scoped to this issue " +
			"alone are removed from the session's Envoy interests, and subscription.remove_requested and then " +
			"subscription.removed are appended on the issue. 204. 409 NOT_REMOVABLE where only a broader topic matches, " +
			"404 SUBSCRIBER_NOT_FOUND for a session that is not subscribed, 502 ENVOY_UNSUBSCRIBE_FAILED, 503 " +
			"ENVOY_UNAVAILABLE. An issue that does not exist or whose project the caller cannot see answers 404 " +
			"ISSUE_NOT_FOUND, before the Envoy listener is asked. For a project-scoped broker token, the project " +
			"check instead returns 403 PROJECT_SCOPE for a missing issue or a project the token cannot access. " +
			"The person scope permits removing another session's subscription; it does not grant access to the issue.",
		Handler:  s.unsubscribeIssueSessionV2,
		Resource: "subscribers", Kind: kindItem, Key: "{session_id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusNoContent},
		Scope: scopeProject, ProjectOf: projectPathIssue, SessionPath: "session_id",
		Refusals: unsubscribeRefusals(undeclaredKeyRefusal, issueMissingRefusal, unsubscribeOfAnotherSessionRefusal),
	}
})
