package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/work-record/delivery-set", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "Record the pull requests that deliver this issue and the task each request serves.",
		Handler:     s.putWorkDeliverySet, Resource: "work-delivery-set", Kind: kindComputation, NoRequestKey: true,
		Body:  requestBody{Kind: bodyJSON, Type: engineevent.EngineDeliverySetRequest{}},
		Shape: routeShape{Status: http.StatusOK, Response: engineevent.EngineHTTPAnswer{}},
	}
})
