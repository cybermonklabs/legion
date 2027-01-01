package asks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type askRewriteStreamQuery struct {
	At *string `query:"at"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/asks/{id}/rewrites/stream", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: "GET /api/v2/asks/{id}/rewrite accepting text/event-stream takes the place of this route. " +
			"The draft of the ask's Rewrite as the model writes it, as server-sent events to the person who " +
			"pressed: an `event: draft` frame whose `data:` is {\"body\": the question so far} each time the draft " +
			"changes, and `data:` null where a new try of the model call starts again, then one `event: end` frame with " +
			"`data:` {} once the run no longer runs or its bound passed. The stream ends with no end frame once the " +
			"credential that opened it no longer resolves. Any other caller who reads the ask gets the end " +
			"frame alone. A reader that connects again gets the whole draft at once, so it takes no Last-Event-ID. An ask " +
			"with no run in progress answers one end frame. Supply the Rewrite response's at to read only that run. " +
			"If that run is not current or at is invalid, the stream sends one end frame. It reads as the ask reads: " +
			"an ask of a project the caller does not read answers as one that does not exist, 404 NOT_FOUND.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			input := core.V2Query[askRewriteStreamQuery](r)
			(&Server{Server: s}).AskRoutes().StreamRewrite(w, r, input.At)
		},
		Resource: "stream", Kind: routing.KindStream,
		Query: askRewriteStreamQuery{},
		Shape: core.RouteShape{
			Status:             http.StatusOK,
			Opaque:             "the draft is a text/event-stream of event:/data: frames, not one JSON body",
			OpaqueContentTypes: []string{"text/event-stream"},
		},
		IDs: &routing.IDRoute{Kind: "ask", NotFound: apicode.NotFound},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, rewriteAskIDRefusal,
			{Condition: apicode.AskMissing, Code: apicode.NotFound},
		},
	}
})
