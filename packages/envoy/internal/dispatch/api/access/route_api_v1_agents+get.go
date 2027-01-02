package access

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodGet,
	Pattern:    "/api/v1/agents",
	Caller:     routing.Caller{Kind: routing.CallerSignedIn},
	Sight:      routing.SightOpenOnly,
	OwnerRules: []store.OwnerRule{store.OwnerListsSuspendedSessions},
	Description: fmt.Sprintf("Live sessions with roles, capabilities, the number of open asks that the caller can open, and "+
		"last activity, from Dispatch's shared copy of the Envoy listener's session list, at most %d s old. "+
		"Includes only sessions the caller may read. "+core.AgentRosterScope+" "+
		"The response includes live and unresponsive Envoy sessions, and suspended sessions. Each row has session_id, title, dir, "+
		"machine_id, roles, capabilities, state, and last_seen. "+core.AgentSuspendedText+" "+core.AgentSuspendedSinceText+" "+
		core.AgentFromRecordText+" "+core.SessionHeldText+" "+
		"Rows sort by latest heartbeat first, then by session_id. If the listener's session list is still refilling, the route returns 503 ENVOY_REFILLING. "+
		"Retry-After is the listener's value, or %s seconds if it did not send one. If the listener is "+
		"unreachable, the route returns 503 ENVOY_UNAVAILABLE. Dispatch can reuse the refusal for up to %d "+
		"seconds without calling the listener again. Neither refusal is an empty list.",
		core.WholeDurationUnits(core.RouteRosterTTL, time.Second), core.EnvoyRefillingRetryAfter,
		core.WholeDurationUnits(core.RouteRosterSilenceTTL, time.Second)),
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listAgents(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/agents"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: []core.AgentResponse{},
		TaggedAtV1: "A page that reads every session polls this list while it is open. Each row carries its " +
			"session's last_seen, which every heartbeat moves, and its last activity, open asks and held messages, so a poll " +
			"that names the tag of the list it holds is answered 304 with no body only while no session joined, " +
			"left, or moved one of those.",
	},
})
