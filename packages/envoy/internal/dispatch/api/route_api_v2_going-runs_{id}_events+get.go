package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}/events", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Stream the caller's run frames after Last-Event-ID, without those that name an issue or a project the caller cannot see now. Each event's name is one that Dispatch writes: reply, text, call, block, plan, row or end. Reply, text, call and block events are left out while the caller cannot see an issue or a project that a tool result of the run, or of an earlier run in its conversation, named. A plan, row or end event whose reason names one keeps its state and loses the reason. An end event's reason is Dispatch's own words for a code, or a sentence that says Dispatch does not know the reason. The stream closes after the run ends, when the caller's credential ends, or after five minutes with no frame.",
		Handler:     s.streamGoingRunEvents, Resource: "events", Kind: kindStream,
		Read: readNoHistory, Shape: routeShape{Status: http.StatusOK, Opaque: "server-sent events with an id, name and JSON data per frame", OpaqueContentTypes: []string{"text/event-stream"}},
		IDs: &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingStreamsFull, Code: apicode.GoingRunReadersFull}},
	}
})
