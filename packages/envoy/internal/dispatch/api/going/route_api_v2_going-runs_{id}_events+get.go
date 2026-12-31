package going

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}/events", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightOwnForAPI,
		Description: "Stream the caller's run frames after Last-Event-ID. The stream closes after the run ends, after five minutes with no frame, or, with no end frame, once the credential that opened it no longer resolves or may no longer read the run (GET /api/v2/going-runs/{id}).",
		Handler:     (&Server{Server: s}).streamGoingRunEvents, Resource: "events", Kind: core.KindStreamForAPI,
		Read: core.ReadNoHistory, Shape: core.RouteShape{Status: http.StatusOK, Opaque: "server-sent events with an id, name and JSON data per frame", OpaqueContentTypes: []string{"text/event-stream"}},
		IDs: &core.IdRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingStreamsFull, Code: apicode.GoingRunReadersFull}},
		RefusalForm: core.RefusalProblem,
	}
})
