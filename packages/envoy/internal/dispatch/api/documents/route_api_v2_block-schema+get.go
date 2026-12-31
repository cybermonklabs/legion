package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/block-schema", Caller: core.CallerRule{Kind: core.CallerNoneForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightDeploymentForAPI,
		Read:        s.DeclaredRead("GET /api/v1/schema/blocks"),
		Description: "The typed document block schema as JSON, the bytes pre-rendered.",
		Handler:     (&Server{Server: s}).getBlockSchemaBytes,
		Resource:    "block-schema", Kind: core.KindBytesForAPI,
		Shape: core.RouteShape{
			Status:             http.StatusOK,
			Opaque:             "the block schema is pre-rendered JSON bytes (pmdoc.SchemaJSON), written as they stand",
			OpaqueContentTypes: []string{"application/json"},
		},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
