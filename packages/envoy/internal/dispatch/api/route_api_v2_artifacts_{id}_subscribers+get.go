package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/subscribers", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/artifacts/{id}/subscribers"),
		Description: "The sessions subscribed to a project document's topics, newest heartbeat first, for every " +
			"authenticated caller that sees the document's project, but no session that holds a Legion role of a " +
			"project the caller does not see, or that the listener's Legion agent registry names an agent of one, a " +
			"stopped agent's included; removable false where only a " +
			"broader topic matches, which via names. limit 1 to 200 (default 50) and offset. " +
			"An issue's document is 400 ARTIFACT_LINKED, a conversation's file 400 ARTIFACT_AGENT_OWNED; 503 " +
			"ENVOY_UNAVAILABLE or ENVOY_REFILLING when the listener cannot answer; 404 ARTIFACT_NOT_FOUND for a " +
			"document that does not exist or is of a project the caller does not see.",
		Handler:  s.listArtifactSubscribersV2,
		Resource: "subscribers", Kind: kindCollection, Key: "{session_id}",
		Query:    artifactSubscribersV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[subscriber]{}},
		IDs:      v2DocumentIDs(),
		Refusals: listRefusals(projectDocumentRefusals(envoyListenerRefusals(documentDeletedRefusal)...)...),
	}
})
