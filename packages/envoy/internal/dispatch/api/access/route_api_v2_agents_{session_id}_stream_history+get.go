package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/stream/history", Caller: routing.Caller{Kind: routing.CallerPerson},
		Sight: routing.SightOpenOnly,
		Read:  routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory, RefuseReadOnly: true},
		Description: "Relay one page of earlier conversation frames from the named session, oldest first. " +
			"Send the opaque before cursor, or before=probe to check for history support without reading turns. " +
			"A cursor that the session gave for a picture is answered with one piece of the picture's bytes in image, " +
			"the cursor of its next piece, and an empty frames array. " +
			"A successful probe returns an empty frames array. A valid reply is relayed unchanged, with the optional " +
			"supported field absent unless the session supplied it. A probe that sends the request header " +
			contracts.DispatchAgentHistoryProbeHeader + ": true is answered 200 with an empty frames array and supported:false " +
			"where the session's reply is missing, timed out or invalid. Such a reply is 409 AGENT_HISTORY_NO_ANSWER on a probe " +
			"without that header and on a read of any other cursor, with the header or without it. " +
			"A Dispatch older than the header ignores it and answers such a probe 409 AGENT_HISTORY_NO_ANSWER, " +
			"so a client reads both answers as no history support. " +
			"A session whose turns the caller may not read answers like one that sends no reply, also where the caller's access ended during the wait. " +
			"Dispatch does not store or cache the page. A relay failure is 503 STREAM_UNAVAILABLE. " +
			"Like the live socket, this route does not accept read-only credentials.",
		Handler:  (&Server{Server: s}).getAgentStreamHistory,
		Resource: "history", Kind: routing.KindSingleton,
		Query: agentStreamHistoryQuery{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: agentStreamHistoryResponse{},
			NoETag: "Each read relays a request to the live session, which a 304 would send as well, " +
				"and Dispatch keeps nothing of the page it relays, so no cache may keep it either " +
				"(private, no-store, getAgentStreamHistory).",
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.HistorySessionNotUUID, Code: apicode.SessionIDInput},
			{Condition: apicode.HistoryCursorInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.HistoryUnanswered, Code: apicode.AgentHistoryNoAnswer},
			{Condition: apicode.HistoryUnavailable, Code: apicode.StreamUnavailable},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
