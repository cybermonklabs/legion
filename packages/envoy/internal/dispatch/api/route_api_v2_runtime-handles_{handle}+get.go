package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/runtime-handles/{handle}", Auth: authAny, Versions: onlyV2,
		Sight:       sightUntilPrivate,
		Read:        readNoHistory,
		Description: "Resolve a runtime handle to its brief, checkout and current inputs using the project's runtime credential.",
		Handler:     s.getRuntimeHandle, Resource: "runtime-handles", Kind: kindItem, Key: "{handle}",
		Shape: routeShape{Status: http.StatusOK, Response: engineevent.EngineRuntimeHandle{}},
	}
})
