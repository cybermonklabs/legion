package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type routeStatusArgument struct {
	Status       string   `json:"status"`
	Answered     bool     `json:"answered"`
	Live         []string `json:"live"`
	Unresponsive []string `json:"unresponsive"`
}

func RouteStatusPredicate(parameter int) string {
	roster := fmt.Sprintf("$%d::jsonb", parameter)
	return `(i.route is not null and (case
			when not (` + roster + `->>'answered')::boolean then '` + model.RouteUnknown + `'
			when ` + roster + `->'live' ? i.route then '` + model.RouteLive + `'
			when ` + roster + `->'unresponsive' ? i.route then '` + model.RouteHolderUnresponsive + `'
			else '` + model.RouteNoHolder + `' end) = ` + roster + `->>'status')`
}

func RouteStatusArgumentOf(roster RouteRoster, routeStatus string) ([]byte, error) {
	argument := routeStatusArgument{Status: routeStatus, Answered: roster.Answered, Live: []string{}, Unresponsive: []string{}}
	if roster.Answered {
		reachable := make([]string, 0, len(roster.Sessions)+len(roster.holders))
		for _, session := range roster.Sessions {
			reachable = append(reachable, "session:"+session.SessionID)
		}
		for role := range roster.holders {
			reachable = append(reachable, "role:"+role)
		}
		for _, route := range reachable {
			switch *roster.Reach(&route).RouteStatus {
			case model.RouteLive:
				argument.Live = append(argument.Live, route)
			case model.RouteHolderUnresponsive:
				argument.Unresponsive = append(argument.Unresponsive, route)
			}
		}
	}
	return json.Marshal(argument)
}

func (s *Server) boardClaimRoster(w http.ResponseWriter, r *http.Request) (RouteRoster, bool) {
	roster, err := s.readRouteRosterOnArrival(r.Context())
	switch {
	case err != nil:
		s.WriteHandlerError(w, r, err)
	case roster.Answered:
		return roster, true
	case roster.Reason == model.RouteReasonRefilling:
		WriteEnvoyRefilling(w, r, roster.RetryAfter)
	default:
		WriteError(w, r, apicode.EnvoyUnavailable,
			"the Envoy listener did not answer, so Dispatch cannot tell which issue claims can be taken")
	}
	return RouteRoster{}, false
}

func (r RouteRoster) blockingClaimHolders(now time.Time) []string {
	blocked := make([]string, 0, len(r.entries))
	for id, index := range r.entries {
		session := r.Sessions[index]
		if !judgeClaim(session.State, session.LastSeen, now).takeable {
			blocked = append(blocked, id)
		}
	}
	return blocked
}
