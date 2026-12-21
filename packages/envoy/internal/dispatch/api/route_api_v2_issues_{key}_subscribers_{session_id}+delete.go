package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/issues/{key}/subscribers/{session_id}", Auth: authAny, Versions: onlyV2,
		Description: "Unsubscribe a session from an issue's topics: a session removes its own subscription with no " +
			"scope, a bearer that proves no session naming itself in actor, and removing another session's needs the " +
			"person scope, 403 OAUTH_SCOPE_REQUIRED. Where the native removal step is on, a credential that proves no " +
			"session and holds no person scope is refused 403 OAUTH_SCOPE_REQUIRED, so only the session's own " +
			"broker-issued credential or a person removes it. Such a credential whose actor names a session records the " +
			"time of its kind's last removal, at either value of the step, and where that time cannot be stored the " +
			"DELETE answers 503 ENVOY_UNAVAILABLE and removes nothing. The topics scoped to this issue " +
			"alone are removed from the session's Envoy interests, and subscription.remove_requested and then " +
			"subscription.removed are appended on the issue. 204. 409 NOT_REMOVABLE where only a broader topic matches, " +
			"404 SUBSCRIBER_NOT_FOUND for a session that is not subscribed, 502 ENVOY_UNSUBSCRIBE_FAILED, 503 " +
			"ENVOY_UNAVAILABLE, 404 ISSUE_NOT_FOUND for an issue that does not exist or, to a caller that removes " +
			"without the person scope, is of a project the caller does not see, answered before any refusal the " +
			"handler makes and before the Envoy listener is asked. A person at a browser and a credential holding the " +
			"person scope remove a subscription whatever projects their credential lists.",
		Handler:  s.unsubscribeIssueSessionV2,
		Resource: "subscribers", Kind: kindItem, Key: "{session_id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusNoContent},
		Scope: scopeProject, ProjectOf: projectPathIssue, SessionPath: "session_id",
		Refusals: unsubscribeRefusals(undeclaredKeyRefusal, issueMissingRefusal, unsubscribeOfAnotherSessionRefusal),
	}
})
