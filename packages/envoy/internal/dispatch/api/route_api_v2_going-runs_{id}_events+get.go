package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}/events", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightOwnForAPI,
		Description: "Stream the caller's run frames after Last-Event-ID, without those that name an issue or a project the caller cannot see now. Each event's name is one that Dispatch writes: reply, text, call, block, plan, row or end. Reply, text, call and block events are left out while the caller cannot see an issue or a project that the run, or an earlier run in its conversation, read. A plan, row or end event whose reason names one keeps its state and loses the reason. An end event's reason is Dispatch's own words for a code, or a sentence that says Dispatch does not know the reason. The stream closes after the run ends, after five minutes with no frame, or, with no end frame, once the credential that opened it no longer resolves.",
		Handler:     (&server{Server: s}).streamGoingRunEvents, Resource: "events", Kind: core.KindStreamForAPI,
		Read: core.ReadNoHistory, Shape: core.RouteShape{Status: http.StatusOK, Opaque: "server-sent events with an id, name and JSON data per frame", OpaqueContentTypes: []string{"text/event-stream"}},
		IDs: &core.IdRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingStreamsFull, Code: apicode.GoingRunReadersFull}},
	}
})
