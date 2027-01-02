package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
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
			"first, then by session_id; sort=-session_id and sort=last_seen reverse every term of those. next is the address " +
			"of the next page, to be sent as it stands, and null on the last page. In the order of session_id, a reader " +
			"that follows next gets each session that is in the list from the first page to the last once, whatever joins " +
			"or leaves. A heartbeat moves a session in the order of last_seen, and with offset a session that leaves moves " +
			"those behind it, so a reader of several pages in that order or with offset can miss a session. " +
			"limit 0 to 200 (default 50) and offset; limit=0 answers the count alone. total is the number " +
			"of sessions in the list, on each page. 503 ENVOY_UNAVAILABLE where " +
			"Dispatch has no listener configured, 503 ENVOY_REFILLING with a Retry-After while the listener refills " +
			"its list, and 503 for as long as the listener has not answered.",
		Handler:  (&Server{Server: s}).listAgentsV2,
		Resource: "agents", Kind: routing.KindCollection, Key: "{session_id}",
		Query:    agentsV2Query{},
		Orders:   []keyset.Order{agentsBySessionID, agentsByLastSeen},
		List:     routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: agentsPage{}},
		Refusals: core.PagedListRefusals(core.EnvoyListenerRefusals()...),
	}
})
