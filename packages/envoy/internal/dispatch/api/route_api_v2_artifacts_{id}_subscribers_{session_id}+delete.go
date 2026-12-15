package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/artifacts/{id}/subscribers/{session_id}", Auth: authAny, Versions: onlyV2,
		Description: "Unsubscribe a session from a project document's topics: a session removes its own subscription " +
			"with no scope, a bearer that proves no session naming itself in actor, and removing another session's " +
			"needs the person scope, 403 OAUTH_SCOPE_REQUIRED. The topics scoped to this " +
			"document alone are removed from the session's Envoy interests, and subscription.remove_requested and then " +
			"subscription.removed are appended on the document. 204. 409 NOT_REMOVABLE where only a broader topic matches, " +
			"404 SUBSCRIBER_NOT_FOUND for a session that is not subscribed, 502 ENVOY_UNSUBSCRIBE_FAILED, 503 " +
			"ENVOY_UNAVAILABLE, 400 ARTIFACT_LINKED or ARTIFACT_AGENT_OWNED, 404 ARTIFACT_NOT_FOUND for a document that " +
			"does not exist or, to a caller that removes without the person scope, is of a project the caller does not " +
			"see, answered before any refusal the handler makes and before the Envoy listener is asked. A person at a " +
			"browser and a credential holding the person scope remove a subscription whatever projects their " +
			"credential lists.",
		Handler:  s.unsubscribeArtifactSessionV2,
		Resource: "subscribers", Kind: kindItem, Key: "{session_id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusNoContent},
		Scope: scopeProject, ProjectOf: projectPathArtifact, SessionPath: "session_id",
		IDs:      v2DocumentIDs(),
		LoneCRs:  loneCRV2SubscriberRule,
		Refusals: unsubscribeRefusals(projectDocumentRefusals(undeclaredKeyRefusal, unsubscribeOfAnotherSessionRefusal, documentDeletedRefusal, actSessionInputRefusal)...),
	}
})
