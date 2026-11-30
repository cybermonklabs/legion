package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/reference-row-count", Auth: authAny,
		Read: readNoHistory,
		Description: "How many rows an issue's Referenced by list holds on one surface of the dashboard, {count}: the rows the " +
			"pages of GET /api/v2/reference-rows hold joined, read with the same to, surface, kind and node_kind, which mean what " +
			"they mean there and are refused as they are there (400 INVALID_REFERENCE for a target that is no issue, 400 " +
			"INVALID_QUERY for a surface, a kind or a node_kind missing). It checks every link of the issue, so it costs about " +
			"what GET /api/v1/references?to=<the issue> costs, apart from the page, which reads only its own rows. 404 NOT_FOUND " +
			"for an issue that does not exist.",
		Handler:  s.getReferenceRowCountV2,
		Resource: "reference-row-count", Kind: kindReport,
		Query:    referencedByCountV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: referencedByCountV2{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, referenceInvalidRefusal, {Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound}},
	}
})
