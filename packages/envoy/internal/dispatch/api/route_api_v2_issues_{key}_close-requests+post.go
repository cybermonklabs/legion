package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/close-requests", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Resource: "close-requests", Kind: kindComputation,
		Description: "The issue's project daemon requests a verified close while its A1 cursor is current.",
		Handler: s.postEngineCloseRequest,
		Body: requestBody{Kind: bodyJSON, Type: engineevent.EngineCloseRequest{}},
		Shape: routeShape{Status: http.StatusOK, Response: engineevent.EngineHTTPAnswer{}},
		Scope: scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true,
		NoCommand: "The Legion A1 cursor makes this request directly.",
	}
})
