package api

import (
	"fmt"
	"net/http"
	"time"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/agents", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/agents"),
		Description: fmt.Sprintf("The sessions of Dispatch's shared copy of the Envoy listener's session list, at most %d s old. "+
			"Each row describes a live or unresponsive session, with session_id, title, dir, machine_id, roles, "+
			"capabilities and last_seen. open_asks counts its open asks on open issues and documents. last_activity "+
			"is the time of its newest event, null for none. Rows sort by newest heartbeat first, then session_id. "+
			"limit 1 to 200 (default 50) and offset, in {items, total, limit, offset}. A refilling listener returns "+
			"503 ENVOY_REFILLING with its Retry-After, or %s seconds if it sent none. An unreachable or unconfigured "+
			"listener returns 503 ENVOY_UNAVAILABLE. Dispatch can reuse a listener refusal for up to %d seconds "+
			"without another listener call. Neither refusal is an empty list.",
			wholeDurationUnits(routeRosterTTL, time.Second), envoyRefillingRetryAfter,
			wholeDurationUnits(routeRosterSilenceTTL, time.Second)),
		Handler:  s.listAgentsV2,
		Resource: "agents", Kind: kindCollection, Key: "{session_id}",
		Query:    agentsV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[agentResponse]{}},
		Refusals: listRefusals(envoyListenerRefusals()...),
	}
})
