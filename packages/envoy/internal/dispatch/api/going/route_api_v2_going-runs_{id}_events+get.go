package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}/events", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn,
		Going: goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Description: "Stream the caller's run frames after Last-Event-ID. " +
			"Each event's name is one that Dispatch writes: reply, text, replace, call, block, plan, row or end. " +
			"When the caller can no longer see something that Dispatch read for the run, one reply frame with a fixed sentence and no id stands for all that Dispatch said in it; its plan, row and end frames still come. " +
			"When a run does not say what Dispatch read for it, the frames that name an issue or a project the caller cannot see now are left out. " +
			"Its reply, text, call and block frames are also left out while the caller cannot see an issue or a project that the run, or an earlier run in its conversation, read. " +
			"A plan, row or end frame whose reason names one keeps its state and loses the reason. " +
			"An end event's reason is Dispatch's own words for a code, or a sentence that says Dispatch does not know the reason. " +
			"A read's call frame comes when the read starts, with state running, and again when it ends, with state done and the same step and call; a read that Dispatch holds until it knows that the question needs it shows only its end. " +
			"The stream closes after the run ends, after five minutes with no frame, or, with no end frame, once the credential that opened it no longer resolves or may no longer read the run (GET /api/v2/going-runs/{id}).",
		Handler: (&Server{Server: s}).streamGoingRunEvents, Resource: "events", Kind: routing.KindStream,
		Read: core.ReadNoHistory, Shape: core.RouteShape{Status: http.StatusOK, Opaque: "server-sent events with an id, name and JSON data per frame", OpaqueContentTypes: []string{"text/event-stream"}},
		IDs: &routing.IDRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingStreamsFull, Code: apicode.GoingRunReadersFull}},
	}
})
