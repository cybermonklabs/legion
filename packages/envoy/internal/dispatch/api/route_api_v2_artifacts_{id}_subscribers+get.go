package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/subscribers", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Read:  declaredRead("GET /api/v1/artifacts/{id}/subscribers"),
		Description: "Sessions subscribed to a project document's topics whose proved registrations the caller can reach, " +
			"newest heartbeat first. A broader topic alone makes removable false and appears in via. " +
			"limit 1 to 200 (default 50) and offset. Total counts only visible sessions. An issue's document is " +
			"400 ARTIFACT_LINKED, and a conversation's file is 400 ARTIFACT_AGENT_OWNED. If the listener cannot " +
			"answer, Dispatch returns 503 ENVOY_UNAVAILABLE or ENVOY_REFILLING. A document that does not exist or whose " +
			"project the caller cannot see is 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.listArtifactSubscribersV2,
		Resource: "subscribers", Kind: kindCollection, Key: "{session_id}",
		Query:    artifactSubscribersV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[subscriber]{}},
		IDs:      v2DocumentIDs(),
		Refusals: listRefusals(projectDocumentRefusals(envoyListenerRefusals(documentDeletedRefusal)...)...),
	}
})
