package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/force-start-requests/{request_id}", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Read the original authorized Force start request and its durable daemon result under this issue's read access. " +
			"result is null while pending, including after the deadline when no decision has been published. " +
			"An existing result is returned unchanged after the deadline and in later generations. This read creates no operation and writes nothing. " +
			"A missing request, or one belonging to another issue, is 404 FORCE_START_REQUEST_NOT_FOUND.",
		Handler:  s.getForceStart,
		Resource: "force-start-requests", Kind: kindItem, Key: "{request_id}",
		Read:  readNoHistory,
		Shape: routeShape{Status: http.StatusOK, Response: model.ForceStartRequestState{}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal,
			{Condition: apicode.ForceStartRequestMissing, Code: apicode.ForceStartRequestNotFound},
		},
	}
})
