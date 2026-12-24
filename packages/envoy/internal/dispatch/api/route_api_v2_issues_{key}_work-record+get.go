package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/work-record", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory,
		Description: "Read the issue's work record: tasks, decisions, requests, reports, obligations and deliveries.",
		Handler:     s.getWorkRecord, Resource: "work-record", Kind: kindSingleton,
		Shape: routeShape{Status: http.StatusOK, Response: engineevent.EngineWorkRecord{}},
	}
})
