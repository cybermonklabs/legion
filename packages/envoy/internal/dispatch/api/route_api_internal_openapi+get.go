package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// OpenAPIInternalPath is the address of the document of the calls under /api/internal.
const OpenAPIInternalPath = core.InternalPrefix + "/openapi"

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/openapi", Caller: routing.Caller{Kind: routing.CallerNone}, Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.AnyProgram}},
		Sight:    routing.SightDeployment, Read: core.ReadNoHistory,
		Description: "Read the OpenAPI 3.1 document of this server's calls under /api/internal, which only Dispatch's own " +
			"programs make and which GET /api/v2/openapi and GET /api/v2 do not mention. It works as GET /api/v2/openapi does: " +
			"it needs no credential, is rendered once before the server listens, and answers gzip, strong ETags and 304 in the same way. " +
			"But an approve-only token, which reads the public document, is refused here: 403 APPROVE_ONLY_TOKEN.",
		Handler:  func(w http.ResponseWriter, r *http.Request) { s.OpenAPIInternalHandler(w, r) },
		Resource: "openapi", Kind: routing.KindBytes,
		Shape: core.RouteShape{
			Status:             http.StatusOK,
			Opaque:             "the pre-rendered OpenAPI document is written as JSON bytes",
			OpaqueContentTypes: []string{"application/json"},
			Also:               []routing.StatusBody{{Status: http.StatusNotModified}},
		},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal},
	}
})
