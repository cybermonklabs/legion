package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/asks/{id}/rewrites/stream", Caller: callerRule{Kind: callerSignedIn},
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "The draft of the ask's Rewrite as the model writes it, as server-sent events to the person who " +
			"pressed: an `event: draft` frame whose `data:` is {\"body\": the question so far} each time the draft " +
			"changes, and `data:` null where a new try of the model call starts again, then one `event: end` frame with " +
			"`data:` {} once the run no longer runs or its bound passed. Any other caller who reads the ask gets the end " +
			"frame alone. A reader that connects again gets the whole draft at once, so it takes no Last-Event-ID. An ask " +
			"with no run in progress answers one end frame. It reads as the ask reads: an ask of a project the caller " +
			"does not read answers as one that does not exist, 404 NOT_FOUND.",
		Handler:  s.streamAskRewrite,
		Resource: "stream", Kind: kindStream,
		Shape: routeShape{
			Status:             http.StatusOK,
			Opaque:             "the draft is a text/event-stream of event:/data: frames, not one JSON body",
			OpaqueContentTypes: []string{"text/event-stream"},
		},
		IDs: &idRoute{Kind: "ask", NotFound: apicode.NotFound},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, rewriteAskIDRefusal,
			{Condition: apicode.RewriteStreamAskMissing, Code: apicode.NotFound},
		},
		RefusalForm: RefusalProblem,
	}
})
