package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/issues/{key}/subscribers/{session_id}", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Where the native removal step is on, a path session id outside catch-up's shared request bounds " +
			"(over 1,905 bytes, invalid UTF-8 or a control character) answers 400 before any removal event, " +
			"unproven-removal time or removal RPC. With the step off, the legacy answers are unchanged. " +
			"Unsubscribe a session from an issue's topics: a session removes its own subscription with no " +
			"scope, a bearer that proves no session naming itself in actor, and removing another session's needs the " +
			"person scope, 403 OAUTH_SCOPE_REQUIRED. Where the native removal step is on, a credential that proves no " +
			"session and holds no person scope is refused 403 OAUTH_SCOPE_REQUIRED, so only the session's own " +
			"broker-issued credential or a person removes it. Such a credential whose actor names a session records the " +
			"time of its kind's last removal, at either value of the step, and where that time cannot be stored the " +
			"DELETE answers 503 ENVOY_UNAVAILABLE and removes nothing. The topics scoped to this issue " +
			"alone are removed from the session's Envoy interests, and subscription.remove_requested and then " +
			"subscription.removed are appended on the issue. Where the step is on, the removal completes only once " +
			"catch-up has also removed the topics from the session's native contexts: until then it answers 503 " +
			"ENVOY_UNAVAILABLE with Retry-After, the removal stays pending and Dispatch's sweep finishes it, a repeat " +
			"under the same Idempotency-Key answers the removal as it stands then, never 409 KEY_COMMITTED, and once " +
			"the removal has completed answers 404 SUBSCRIBER_NOT_FOUND where it removed nothing (none_removed on its " +
			"subscription.removed) and 204 otherwise. A session with no legacy follow of the issue still has catch-up " +
			"asked, and its removal removed nothing, answering 404 SUBSCRIBER_NOT_FOUND, where catch-up found none or " +
			"answered not_native. 204. 409 NOT_REMOVABLE where only a broader topic matches, " +
			"404 SUBSCRIBER_NOT_FOUND for a session that is not subscribed, 502 ENVOY_UNSUBSCRIBE_FAILED where the " +
			"listener or, with the step on, catch-up refuses the removal, 503 " +
			"ENVOY_UNAVAILABLE. An issue that does not exist or whose project the caller cannot see answers 404 " +
			"ISSUE_NOT_FOUND, before the Envoy listener is asked. For a project-scoped broker token, the project " +
			"check instead returns 403 PROJECT_SCOPE for a missing issue or a project the token cannot access. " +
			"The person scope permits removing another session's subscription; it does not grant access to the issue.",
		Handler:  s.unsubscribeIssueSessionV2,
		Replay:   s.replayRemoval,
		Resource: "subscribers", Kind: kindItem, Key: "{session_id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusNoContent},
		Scope: scopeProject, ProjectOf: projectPathIssue, SessionPath: "session_id",
		Refusals: unsubscribeRefusals(undeclaredKeyRefusal, issueMissingRefusal, unsubscribeOfAnotherSessionRefusal),
	}
})
