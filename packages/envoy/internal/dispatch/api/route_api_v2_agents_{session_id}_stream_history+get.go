package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/stream/history", Auth: authAny,
		Read: readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory, RefuseReadOnly: true},
		Description: "Relay one page of earlier conversation frames from the named session, oldest first. " +
			"Send the opaque before cursor, or before=probe to check for history support without reading turns. " +
			"A successful probe returns an empty frames array. The optional boolean answer_unsupported is valid only with before=probe; " +
			"with any other cursor it is 400 INVALID_QUERY. When answer_unsupported=true, a missing, timed-out or invalid reply " +
			"returns 200 with an empty frames array and supported:false. Other successful replies are relayed unchanged, " +
			"with the optional supported field absent unless the session supplied it. Without answer_unsupported=true, " +
			"a missing, timed-out or invalid reply remains 409 AGENT_HISTORY_NO_ANSWER. " +
			"Dispatch does not store or cache the page. A relay failure is 503 STREAM_UNAVAILABLE. " +
			"Like the live socket, this route does not accept read-only credentials.",
		Handler:  s.getAgentStreamHistory,
		Resource: "history", Kind: kindSingleton,
		Query: agentStreamHistoryQuery{},
		Shape: routeShape{
			Status: http.StatusOK, Response: agentStreamHistoryResponse{},
			NoETag: "Each read relays a request to the live session, which a 304 would send as well, " +
				"and Dispatch keeps nothing of the page it relays, so no cache may keep it either " +
				"(private, no-store, getAgentStreamHistory).",
		},
		OAuthScopes: v2PersonScope,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.HistorySessionNotUUID, Code: apicode.SessionIDInput},
			{Condition: apicode.HistoryCursorInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.HistoryProbeRequired, Code: apicode.InvalidQuery},
			{Condition: apicode.HistoryUnanswered, Code: apicode.AgentHistoryNoAnswer},
			{Condition: apicode.HistoryUnavailable, Code: apicode.StreamUnavailable},
		},
	}
})
