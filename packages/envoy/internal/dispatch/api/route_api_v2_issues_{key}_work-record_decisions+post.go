package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/work-record/decisions", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "Record a work decision at the expected record revision. Retry the same request ID and body after a lost response.",
		Handler:     s.postWorkDecision, Resource: "work-record-decisions", Kind: kindComputation, NoRequestKey: true,
		Body:  requestBody{Kind: bodyJSON, Type: engineevent.EngineWorkDecisionRequest{}},
		Shape: routeShape{Status: http.StatusOK, Response: engineevent.EngineHTTPAnswer{}},
	}
})
