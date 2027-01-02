// Package routeindex declares the two reads that say what the API is: the index of its routes and its
// OpenAPI document.
package routeindex

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("route-index", routing.Policy{})

// Docs is the skill that guides an agent through the routes.
const Docs = "skill://using-dispatch"

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Description: "This index: every /api/v2 route, sorted by path then method; every route is on one page unless the request names a limit (any of 1 or more) or an offset." +
			" The response uses the list envelope. Its docs member names the skill that guides an agent through the routes, " + Docs + ".",
	},
	Policy: routing.Policy{
		Resource: "routes",
		Kind:     routing.KindCollection,
		Versions: routing.OnlyV2,
		Caller:   routing.Caller{Kind: routing.CallerNone},
		Sight:    routing.SightDeployment,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		List:     routing.ListBounds{Whole: true},
		Refusals: []apicode.Refusal{
			{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
			{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
		},
	},
})

var Document = routing.Declare(Operations, routing.Operation[struct{}, DocumentAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/openapi",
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
	},
	Policy: routing.Policy{
		Resource:            "openapi",
		Kind:                routing.KindBytes,
		Versions:            routing.OnlyV2,
		Caller:              routing.Caller{Kind: routing.CallerNone},
		CallerIntrospection: true,
		Sight:               routing.SightDeployment,
		Read:                routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
	Answers: routing.AnswerForm{
		Opaque:             "the pre-rendered OpenAPI document is written as JSON bytes",
		OpaqueContentTypes: []string{"application/json"},
		Also:               []routing.StatusBody{{Status: http.StatusNotModified}},
	},
})

type ListInput struct {
	Limit  int `query:"limit" minimum:"1"`
	Offset int `query:"offset" minimum:"0" default:"0"`
}

type ListAnswer struct{ Body RouteIndexV2 }

type RouteIndexV2 struct {
	Docs                                         string `json:"docs"`
	dispatchwire.Page[routing.RouteIndexV2Entry] `dispatch:"private"`
}

// DocumentAnswer is the document in the coding that the request takes, or a 304 with no body.
type DocumentAnswer struct {
	Status          int
	ContentType     string `header:"Content-Type" hidden:"true"`
	ContentEncoding string `header:"Content-Encoding" hidden:"true"`
	ETag            string `header:"ETag" hidden:"true"`
	CacheControl    string `header:"Cache-Control" hidden:"true"`
	Body            []byte
}
