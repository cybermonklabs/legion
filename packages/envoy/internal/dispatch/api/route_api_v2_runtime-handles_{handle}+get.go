package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/runtime-handles/{handle}", Auth: authAny, Versions: onlyV2,
		Sight: sightUntilPrivate, Read: readNoHistory,
		Description: "Resolve a runtime handle of a session request to its brief, checkout target and the reports " +
			"it takes as input, for the Legion daemon of the issue's project on its own broker token (legion-status). " +
			"Another caller, and a handle Dispatch does not hold, is 404 ISSUE_NOT_FOUND.",
		Handler: s.getRuntimeHandle, Resource: "runtime-handles", Kind: kindItem, Key: "{handle}",
		Shape:    routeShape{Status: http.StatusOK, Response: engineevent.EngineRuntimeHandle{}},
		Refusals: []apicode.Refusal{issueMissingRefusal},
	}
})
