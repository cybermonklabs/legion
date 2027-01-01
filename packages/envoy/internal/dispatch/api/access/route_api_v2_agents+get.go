package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  s.DeclaredRead("GET /api/v1/agents"),
		Description: "The sessions of Dispatch's copy of the Envoy listener's session list, at most 5 s old: each " +
			"session the caller may read. " + core.AgentRosterScope + " Each session as the listener describes it " +
			"(live or unresponsive), with open_asks, the open asks it asked on open issues and on documents, and " +
			"last_activity, the time of its newest event other than a check-in reminder (check_in.reminded, which " +
			"Dispatch records under the session that it reminds), null for none. " +
			core.AgentFromRecordText + " " + core.SessionHeldText + " " + core.SessionOrderText +
			"limit 1 to 200 (default 50) and offset. 503 ENVOY_UNAVAILABLE where " +
			"Dispatch has no listener configured, 503 ENVOY_REFILLING with a Retry-After while the listener refills " +
			"its list, and 503 for as long as the listener has not answered.",
		Going:    goingapi.Declared{Of: "/agents/{session_id}", After: "after", Noun: "agent session", Label: "title"},
		Handler:  (&Server{Server: s}).listAgentsV2,
		Resource: "agents", Kind: core.KindCollectionForAPI, Key: "{session_id}",
		Query:       agentsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[core.AgentResponse]{}},
		Refusals:    core.ListRefusals(core.EnvoyListenerRefusals(core.SessionPositionRefusal)...),
		RefusalForm: core.RefusalProblem,
	}
})
