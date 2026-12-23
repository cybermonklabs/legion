package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/obligations", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Resource: "obligations", Kind: kindComputation,
		Description: "Record a session-state obligation as the issue's project daemon.",
		Handler:     s.postWorkSessionObligation,
		Body:        requestBody{Kind: bodyJSON, Type: engineevent.EngineObligationRequest{}},
		Shape:       routeShape{Status: http.StatusOK, Response: engineevent.EngineHTTPAnswer{}},
		Scope:       scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true,
		NoCommand: "The Legion daemon records session-state obligations.",
	}
})
