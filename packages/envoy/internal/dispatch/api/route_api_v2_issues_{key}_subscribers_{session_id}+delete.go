package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/issues/{key}/subscribers/{session_id}", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Unsubscribe a session from an issue's topics. A session may remove its own subscription. A bearer " +
			"without a proved session names it in actor. Removing another session's subscription requires the person " +
			"scope (403 OAUTH_SCOPE_REQUIRED). Dispatch appends subscription.remove_requested, then appends " +
			"subscription.removed and returns 204 after the listener confirms removal. A broader topic alone is " +
			"409 NOT_REMOVABLE. A session without a matching subscription or a proved registration the caller can " +
			"reach is 404 SUBSCRIBER_NOT_FOUND. A listener failure may return 502 ENVOY_UNSUBSCRIBE_FAILED or 503 " +
			"ENVOY_UNAVAILABLE. An issue that does not exist or whose project the caller cannot see is 404 " +
			"ISSUE_NOT_FOUND. A project-scoped broker token receives 403 PROJECT_SCOPE for a missing issue or a " +
			"project it cannot access.",
		Handler:  s.unsubscribeIssueSessionV2,
		Resource: "subscribers", Kind: kindItem, Key: "{session_id}",
		Body:    requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape:   routeShape{Status: http.StatusNoContent},
		Resumes: true,
		Scope:   scopeProject, ProjectOf: projectPathIssue, SessionPath: "session_id",
		Refusals: unsubscribeRefusals(undeclaredKeyRefusal, issueMissingRefusal, unsubscribeOfAnotherSessionRefusal),
	}
})
