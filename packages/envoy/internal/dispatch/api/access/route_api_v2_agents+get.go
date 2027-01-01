package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  s.DeclaredRead("GET /api/v1/agents"),
		Description: "The sessions of Dispatch's copy of the Envoy listener's session list, at most 5 s old: each " +
			"session the caller may read. " + core.AgentRosterScope + " Each session as the listener describes it " +
			"(live or unresponsive), with open_asks, the open asks it asked on open issues and on documents that the " +
			"caller can open, and last_activity, the time of its newest event other than a check-in reminder " +
			"(check_in.reminded, which Dispatch records under the session that it reminds), null for none. " +
			core.AgentFromRecordText + " " + core.SessionHeldText + " A session that has ended is not in the list: " +
			"GET /api/v2/known-sessions says whether Dispatch knows it. " +
			"sort=session_id (the default) lists by session_id in byte order; sort=-last_seen lists the newest heartbeat " +
			"first, then by session_id; sort=-session_id and sort=last_seen reverse every term of those. A heartbeat moves " +
			"a session in the order of last_seen, and with offset a session that leaves moves those behind it, so a reader " +
			"of several pages in that order or with offset can miss a session. In the order of session_id, after=<the last " +
			"session_id of a page> starts the next page: it keeps the sessions whose session_id is above it, and it may " +
			"name a session that has left or never was. after with another sort, or with an offset above 0, is 400 " +
			"INVALID_INPUT. limit 0 to 200 (default 50) and offset; limit=0 answers the count alone. total is the number " +
			"of sessions in the list, also with after. 503 ENVOY_UNAVAILABLE where " +
			"Dispatch has no listener configured, 503 ENVOY_REFILLING with a Retry-After while the listener refills " +
			"its list, and 503 for as long as the listener has not answered.",
		Handler:  (&Server{Server: s}).listAgentsV2,
		Resource: "agents", Kind: routing.KindCollection, Key: "{session_id}",
		Query:       agentsV2Query{},
		List:        routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[core.AgentResponse]{}},
		Refusals:    core.ListRefusals(core.EnvoyListenerRefusals(apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput})...),
		RefusalForm: routing.RefusalProblem,
	}
})
