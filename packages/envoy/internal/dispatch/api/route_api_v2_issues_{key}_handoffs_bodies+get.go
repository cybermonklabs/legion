package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/handoffs/bodies", Auth: authAny, Versions: onlyV2,
		Read:        declaredRead("GET /api/v1/issues/{key}/handoffs/bodies"),
		Description: handoffBodiesReadText(apiV2),
		Handler:     s.getHandoffBodiesV2,
		Resource:    "bodies", Kind: kindReport,
		Query: handoffBodiesQuery{},
		Shape: routeShape{Status: http.StatusOK, Response: handoffBodies{}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal,
			{Condition: apicode.QueryHandoffIDMalformed, Code: apicode.HandoffIDInput},
		},
	}
})
