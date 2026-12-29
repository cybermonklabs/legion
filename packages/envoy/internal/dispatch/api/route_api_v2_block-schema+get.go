package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/block-schema", Caller: callerRule{Kind: callerNone}, Versions: onlyV2,
		Sight:       sightDeployment,
		Read:        s.declaredRead("GET /api/v1/schema/blocks"),
		Description: "The typed document block schema as JSON, the bytes pre-rendered.",
		Handler:     s.getBlockSchemaBytes,
		Resource:    "block-schema", Kind: kindBytes,
		Shape: routeShape{
			Status:             http.StatusOK,
			Opaque:             "the block schema is pre-rendered JSON bytes (pmdoc.SchemaJSON), written as they stand",
			OpaqueContentTypes: []string{"application/json"},
		},
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal},
		RefusalForm: RefusalProblem,
	}
})
