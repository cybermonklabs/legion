package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const openAPIV2Pattern = "/openapi"

// OpenAPIV2Path is the mounted path of the server's OpenAPI document.
const OpenAPIV2Path = "/api/v2" + openAPIV2Pattern

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: openAPIV2Pattern, Auth: authPublic, Versions: onlyV2,
		Read: readNoHistory, CallerIntrospection: true,
		Description: "Read the OpenAPI 3.1 document of this server's mounted /api/v2 routes. " +
			"The answer is plain JSON or gzip, each with its own strong ETag and Cache-Control: max-age=300. " +
			"If-None-Match for the chosen representation answers 304 without a body.",
		Handler:  s.getOpenAPIV2,
		Resource: "openapi", Kind: kindBytes,
		Shape: routeShape{
			Status:             http.StatusOK,
			Opaque:             "the pre-rendered OpenAPI document is written as JSON bytes",
			OpaqueContentTypes: []string{"application/json"},
			Also:               []routeAnswer{{Status: http.StatusNotModified}},
		},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
