package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}/events", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Stream the caller's run frames after Last-Event-ID. The stream closes after the run ends, after five minutes with no frame, or, with no end frame, once the credential that opened it no longer resolves.",
		Handler:     s.streamGoingRunEvents, Resource: "events", Kind: kindStream,
		Read: readNoHistory, Shape: routeShape{Status: http.StatusOK, Opaque: "server-sent events with an id, name and JSON data per frame", OpaqueContentTypes: []string{"text/event-stream"}},
		IDs: &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingStreamsFull, Code: apicode.GoingRunReadersFull}},
	}
})
