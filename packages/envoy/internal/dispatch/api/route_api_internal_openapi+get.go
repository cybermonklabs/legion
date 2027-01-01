package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// OpenAPIInternalPath is the address of the document of the calls under /api/internal.
const OpenAPIInternalPath = core.InternalPrefix + "/openapi"

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/openapi", Caller: core.CallerRule{Kind: core.CallerNoneForAPI}, Versions: core.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.AnyProgram}},
		Sight:    core.SightDeploymentForAPI, Read: core.ReadNoHistory,
		Description: "Read the OpenAPI 3.1 document of this server's calls under /api/internal, which only Dispatch's own " +
			"programs make and which GET /api/v2/openapi and GET /api/v2 do not mention. It works as GET /api/v2/openapi does: " +
			"it needs no credential, is rendered once before the server listens, and answers gzip, strong ETags and 304 in the same way. " +
			"But an approve-only token, which reads the public document, is refused here: 403 APPROVE_ONLY_TOKEN.",
		Handler:  func(w http.ResponseWriter, r *http.Request) { s.OpenAPIInternalHandler(w, r) },
		Resource: "openapi", Kind: core.KindBytesForAPI,
		Shape: core.RouteShape{
			Status:             http.StatusOK,
			Opaque:             "the pre-rendered OpenAPI document is written as JSON bytes",
			OpaqueContentTypes: []string{"application/json"},
			Also:               []core.RouteAnswer{{Status: http.StatusNotModified}},
		},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal},
	}
})
