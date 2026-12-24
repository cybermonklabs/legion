package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/session-facts", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Resource: "session-facts", Kind: kindComputation,
		Description: "Record an attempt state as the issue's project daemon.",
		Handler:     s.postSessionFact,
		Body:        requestBody{Kind: bodyJSON, Type: engineevent.EngineSessionFactRequest{}},
		Shape:       routeShape{Status: http.StatusOK, Response: engineevent.EngineHTTPAnswer{}},
		Scope:       scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true,
		NoCommand: "The Legion daemon records session facts.",
	}
})
