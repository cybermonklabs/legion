package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type handoffBodiesV2Query struct {
	IDs string `query:"ids" required:"true"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/handoffs/bodies", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Read:  declaredRead("GET /api/v1/issues/{key}/handoffs/bodies"),
		Description: fmt.Sprintf("Read the bodies of the issue's handoffs named by ids, a comma-separated list of 1 to %d UUIDs. "+
			"The answer has bodies in request order, with null for an ID that belongs to no handoff of the issue, and left, "+
			"the remaining IDs when adding the next entry would take its total past %d bytes. With Dispatch-Trees: 1, "+
			"field_trees counts alongside each body. The first entry always includes its whole body and trees.",
			contracts.HandoffBodiesMaxIDs, contracts.HandoffBodiesMaxBytes),
		Handler:  s.getHandoffBodiesV2,
		Resource: "bodies", Kind: kindReport,
		Query: handoffBodiesV2Query{},
		Shape: routeShape{Status: http.StatusOK, Response: handoffBodies{}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal,
			{Condition: apicode.HandoffBodiesQueryInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.HandoffBodyIDMalformed, Code: apicode.HandoffIDInput},
		},
	}
})
