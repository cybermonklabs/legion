package asks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/draftstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/asks/{id}/rewrite", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: "The newest rewrite of an ask (PUT /asks/{id}/rewrite), {state, by, at, original, reason?, instructions?, block_receipt?} as " +
			"GET /asks/{id} carries it, or null where the ask was never rewritten. It reads as the ask reads: an id no ask has, and " +
			"an ask the caller may not read, are 404 ASK_NOT_FOUND.\n\n" +
			"A request whose Accept names text/event-stream gets the draft of a running rewrite in its place, as the model writes " +
			"it, as server-sent events to the person who pressed: an `event: draft` frame whose `data:` is {\"body\": the question so " +
			"far} each time the draft changes, and `data:` null where a new try of the model call starts again, then one `event: " +
			"end` frame with `data:` {} once the run no longer runs or its bound passed. The stream ends with no end frame once the " +
			"credential that opened it no longer resolves. Any other caller who reads the ask gets the end frame alone. A reader " +
			"that connects again gets the whole draft at once, so it takes no Last-Event-ID. An ask with no run in progress " +
			"answers one end frame.\n\n" +
			"at belongs to the stream alone: the rewrite.at that PUT /asks/{id}/rewrite answered reads only the run it started, and " +
			"a run that is not current, or an at that is no time, answers one end frame. A request for the JSON that gives at is " +
			"400 INVALID_QUERY.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&Server{Server: s}).AskRoutes().ReadRewrite(w, r, core.V2Query[askRewriteStreamQuery](r).At)
		},
		Resource: "rewrite", Kind: routing.KindSingleton,
		Query: askRewriteStreamQuery{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: displaymodel.AskRewriteRead{}, Nullable: true,
			Opaque:             "a request accepting text/event-stream gets the draft, as event:/data: frames and not one JSON body",
			OpaqueContentTypes: []string{draftstream.MediaType},
		},
		IDs: v2AskIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.AskMissingRefusal,
			{Condition: apicode.RewriteRunWithoutStream, Code: apicode.InvalidQuery},
		},
	}
})
