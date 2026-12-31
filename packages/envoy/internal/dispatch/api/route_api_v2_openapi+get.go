package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const openAPIV2Pattern = "/openapi"

const OpenAPIV2Path = "/api/v2" + openAPIV2Pattern

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/openapi", Caller: core.CallerRule{Kind: core.CallerNoneForAPI}, Versions: core.OnlyV2ForAPI,
		Going: goingapi.Declared{LeftOut: "it describes the route table, which the bar reads from the table itself"},
		Sight: core.SightDeploymentForAPI,
		Read:  core.ReadNoHistory, CallerIntrospection: true,
		Description: "Read the OpenAPI 3.1 document of this server's mounted /api/v2 routes, from the emitter that " +
			"writes the committed entries. It lists no test hook in any build: dispatchd-test's hooks are in the test " +
			"hooks' own document alone. The whole-document x-dispatch-invocations member is false in the static " +
			"entries; the served document sets it from DISPATCH_INVOCATIONS before rendering JSON, gzip and ETags. " +
			"The setting defaults to off, accepts on or off, and changes advertising only, never invocation " +
			"handling. Enable it only once every replica handles invocations. With the declaration false, every " +
			"server answers the document its committed /api/v2 entries assemble to, byte for byte. " +
			"The route is public: a request with no credential reads the same bytes as every credential class, " +
			"and it declares no query key but session. The server renders the document once, before it listens, " +
			"and refuses to start when the render fails. " +
			"The answer is gzip for a client whose Accept-Encoding takes it and plain JSON for any other, each " +
			"with its own strong ETag. Answers without a resolved caller carry Cache-Control: max-age=300; " +
			"caller-bearing answers carry private, no-cache so every use revalidates the current caller. " +
			"Caller-bearing errors carry private, no-store unless they already prohibit storage. " +
			"All variants, including 304, vary on Accept-Encoding, Authorization, Cookie, X-Dispatch-User and " +
			"X-Goog-IAP-JWT-Assertion, beside their other Vary fields. " +
			"If-None-Match that names the tag of the coding the server would send, as RFC 9110 section 13.1.2 " +
			"compares it (a list of tags, W/, or * alone), answers 304 without a body when the caller resolved or " +
			"no credential was supplied. With supplied credentials but no resolved caller, the server sends the " +
			"full 200 response so a cache replaces any earlier caller metadata. The other coding's tag answers 200. " +
			"Every answer to a request whose path, as the client sent it, is /api/v2 or under it carries " +
			"Link: </api/v2/openapi>; rel=\"service-desc\" (RFC 8631) once, the router's refusals before any " +
			"route (421 HOST_MISMATCH, 400 FORWARDED_FOR_INVALID, 403 ORIGIN_REFUSED, 404 NO_ROUTE), a redirect " +
			"to a clean path and a 304 included, beside a handler's own Link; no /api/v1 answer carries it. " +
			"A route row can state its command bindings, the reason it has no command, and its data checks, " +
			"which the document writes on the row's /api/v2 operation as x-cli ({\"bindings\": [...]} or " +
			"{\"no_command\": \"<reason>\"}) and x-data-checks, and never on a /api/v1 operation; no row " +
			"states them yet.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			s.OpenAPIV2Handler(w, r)
		},
		Resource: "openapi", Kind: core.KindBytesForAPI,
		Shape: core.RouteShape{
			Status:             http.StatusOK,
			Opaque:             "the pre-rendered OpenAPI document is written as JSON bytes",
			OpaqueContentTypes: []string{"application/json"},
			Also:               []core.RouteAnswer{{Status: http.StatusNotModified}},
		},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
