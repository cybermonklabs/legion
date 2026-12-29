package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		RefusalForm: RefusalProblem,
		Method:      http.MethodGet, Pattern: "/agents/states", Caller: callerRule{Kind: callerSignedIn},
		Sight: sightUntilPrivate,
		Read:  s.declaredRead("GET /api/v1/agents"),
		Description: fmt.Sprintf("The state of each session a page draws, from the copy of the Envoy listener's session "+
			"list that GET /api/v1/agents and GET /api/v2/agents list, at most 5 s old: each session whose id an id "+
			"parameter names and the session that holds each role a role parameter names (a role's claim names one "+
			"session), each once, ordered by session_id, and only sessions the caller may read. "+agentRosterScope+" "+
			"id and role each repeat, 1 to %d values in all. Each item "+
			"holds session_id, title, dir, machine_id, host (machine_id where the listener names no host), "+
			"machine_label where the session's registration named one, roles, "+
			"capabilities, state (live or unresponsive, as the listener judges the session's last registration) and "+
			"last_seen: null for a live session and the listener's epoch milliseconds for an unresponsive one, so a "+
			"heartbeat changes no answer. A missing row does not tell the caller whether the session is running. "+
			"limit 1 to %d (default %d, so one page holds every answer) and offset; {items, total, limit, "+
			"offset}, total the sessions listed. No value, more than %d, an empty value, or a value longer than %d "+
			"bytes is 400 INVALID_QUERY naming the parameter. 503 ENVOY_UNAVAILABLE where Dispatch has no listener "+
			"configured, 503 ENVOY_REFILLING with a Retry-After while the listener refills its list, and 503 for as "+
			"long as the listener has not answered.", contracts.KnownSessionsMax, contracts.KnownSessionsMax,
			contracts.KnownSessionsMax, contracts.KnownSessionsMax, knownSessionIDMax),
		Handler:  s.listAgentStates,
		Resource: "states", Kind: kindCollection,
		Query: agentStatesQuery{},
		List:  listBounds{Default: contracts.KnownSessionsMax, Max: contracts.KnownSessionsMax},
		Shape: routeShape{
			Status: http.StatusOK, Response: page[agentStateRow]{},
			TaggedAtV1: "Every page polls the states of the sessions and roles it draws, and most polls find them as " +
				"they were: a poll that names the tag of the answer it holds is answered 304 with no body.",
		},
		Refusals: listRefusals(envoyListenerRefusals(
			apicode.Refusal{Condition: apicode.AgentStatesNamesInvalid, Code: apicode.InvalidQuery},
		)...),
	}
})
