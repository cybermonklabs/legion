package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/block-schema", Caller: routing.Caller{Kind: routing.CallerNone}, Versions: routing.OnlyV2,
		Sight:       routing.SightDeployment,
		Read:        core.ReadNoHistory,
		Description: "The typed document block schema as JSON, the bytes pre-rendered.",
		Handler:     (&Server{Server: s}).getBlockSchemaBytes,
		Resource:    "block-schema", Kind: routing.KindBytes,
		Shape: core.RouteShape{
			Status:             http.StatusOK,
			Opaque:             "the block schema is pre-rendered JSON bytes (pmdoc.SchemaJSON), written as they stand",
			OpaqueContentTypes: []string{"application/json"},
		},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.ServiceTokenOffRouteRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
