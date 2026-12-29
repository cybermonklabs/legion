package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}/events", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight: sightOwn,
		Description: "Stream the caller's run frames after Last-Event-ID. The stream closes after the run ends or after five minutes with no frame. " +
			"When the caller can no longer see something that Dispatch read for the run, one reply frame with a fixed sentence and no id stands for all that Dispatch said in it; its plan, row and end frames still come.",
		Handler: s.streamGoingRunEvents, Resource: "events", Kind: kindStream,
		Read: readNoHistory, Shape: routeShape{Status: http.StatusOK, Opaque: "server-sent events with an id, name and JSON data per frame", OpaqueContentTypes: []string{"text/event-stream"}},
		IDs: &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingStreamsFull, Code: apicode.GoingRunReadersFull}},
	}
})
