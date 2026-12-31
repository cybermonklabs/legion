package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/broadcasts/{id}", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  s.DeclaredRead("GET /api/v1/broadcasts/{id}"),
		Description: "One broadcast, which needs the person scope, with every recipient whose copy the caller may read: " +
			"the copy it was sent with its delivery attempts, and the replies threaded under it, recipients in the order " +
			"the send named them (a broadcast from before that order was stored falls back to created_at, id). 404 " +
			"BROADCAST_NOT_FOUND for an id no broadcast has, and for a broadcast with no such recipient.",
		Handler:  (&Server{Server: s}).getBroadcast,
		Resource: "broadcasts", Kind: core.KindItemForAPI, Key: "{id}",
		Shape:       core.RouteShape{Status: http.StatusOK, Response: BroadcastRead{}},
		IDs:         &core.IdRoute{Reason: "a broadcast id: one send to many sessions"},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, broadcastMissingRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
