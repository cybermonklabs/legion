package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type routeStatusArgument struct {
	Status       string   `json:"status"`
	Answered     bool     `json:"answered"`
	Live         []string `json:"live"`
	Unresponsive []string `json:"unresponsive"`
}

func routeStatusPredicate(parameter int) string {
	roster := fmt.Sprintf("$%d::jsonb", parameter)
	return `(i.route is not null and (case
			when not (` + roster + `->>'answered')::boolean then '` + model.RouteUnknown + `'
			when ` + roster + `->'live' ? i.route then '` + model.RouteLive + `'
			when ` + roster + `->'unresponsive' ? i.route then '` + model.RouteHolderUnresponsive + `'
			else '` + model.RouteNoHolder + `' end) = ` + roster + `->>'status')`
}

func (s *server) routeStatusRoster(w http.ResponseWriter, r *http.Request, routeStatus string) (*routeRoster, []byte, bool) {
	var roster routeRoster
	if routeStatus != model.RouteUnknown {
		var err error
		if roster, err = s.readRouteRoster(r.Context()); err != nil || !roster.answered {
			return nil, nil, true
		}
	} else {
		roster = s.routeRosterOrUnknown(r.Context())
	}
	encoded, err := routeStatusArgumentOf(roster, routeStatus)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, nil, false
	}
	return &roster, encoded, true
}

// routeStatusArgumentOf encodes the argument a statement cuts route_status=routeStatus by against
// roster (routeStatusPredicate): the routes roster judges live and those it judges
// holder_unresponsive, and whether it answered.
func routeStatusArgumentOf(roster routeRoster, routeStatus string) ([]byte, error) {
	argument := routeStatusArgument{Status: routeStatus, Answered: roster.answered, Live: []string{}, Unresponsive: []string{}}
	if roster.answered {
		reachable := make([]string, 0, len(roster.sessions)+len(roster.holders))
		for _, session := range roster.sessions {
			reachable = append(reachable, "session:"+session.SessionID)
		}
		for role := range roster.holders {
			reachable = append(reachable, "role:"+role)
		}
		for _, route := range reachable {
			switch *roster.reach(&route).RouteStatus {
			case model.RouteLive:
				argument.Live = append(argument.Live, route)
			case model.RouteHolderUnresponsive:
				argument.Unresponsive = append(argument.Unresponsive, route)
			}
		}
	}
	return json.Marshal(argument)
}
