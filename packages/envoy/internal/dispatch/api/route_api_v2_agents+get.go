package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightUntilPrivateForAPI,
		Read:  s.DeclaredRead("GET /api/v1/agents"),
		Description: "The sessions of Dispatch's copy of the Envoy listener's session list, at most 5 s old: each " +
			"session the caller may read. " + agentRosterScope + " Each session as the listener describes it " +
			"(live or unresponsive), with open_asks, the open asks it asked on open issues and on documents, and " +
			"last_activity, the time of its newest event, null for none. The newest heartbeat first, then by session " +
			"id byte for byte. Position: last_seen,session_id, each bound <RFC3339 time>,<session_id>, a session's " +
			"last_seen (epoch milliseconds in its row) written as an RFC3339 time, read to the millisecond, and its " +
			"session_id: after keeps the sessions that follow that position in this order, and before the nearest " +
			"ones that precede it, both answered in this order, and the two together the sessions between them. " +
			"Page by after, the position of the last row a page answered: heartbeats move sessions in the list, so a " +
			"position need name no session that still stands there, and one past the list's end answers an empty " +
			"page. An after or a before that is no time and session id is 400 POSITION_INVALID naming the parameter " +
			"and last_seen,session_id. limit 1 to 200 (default 50); offset reads only 0, and one above 0 is 400 " +
			"INVALID_OFFSET naming after, since the sessions at an offset move with every heartbeat; total the " +
			"number of sessions in the list. 503 ENVOY_UNAVAILABLE where " +
			"Dispatch has no listener configured, 503 ENVOY_REFILLING with a Retry-After while the listener refills " +
			"its list, and 503 for as long as the listener has not answered. 503 DATABASE_UNAVAILABLE with a " +
			"Retry-After where the listener answered and Dispatch could not store that answer, since a page is read " +
			"from the stored copy and is never one of an older answer.",
		Handler:  (&server{Server: s}).listAgentsV2,
		Resource: "agents", Kind: core.KindLog, Key: "{session_id}", Position: lastSeenPosition,
		Query:       agentsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[core.AgentResponse]{}},
		Refusals:    core.ListRefusals(core.EnvoyListenerRefusals(core.PositionRefusal, agentRosterNotStoredRefusal)...),
		RefusalForm: core.RefusalProblem,
	}
})
