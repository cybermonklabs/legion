package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// routeStatusArgument is a page's route_status filter as one statement argument: the state the
// request names, whether the Envoy roster it is judged against answered, and the routes that reach
// a live holder and an unresponsive one in that roster, read once before the statement
// (routeStatusRoster). A page in the one board order cuts itself in SQL with this filter as with
// every other, so it reads the order's index to its limit (routeStatusPredicate).
type routeStatusArgument struct {
	Status       string   `json:"status"`
	Answered     bool     `json:"answered"`
	Live         []string `json:"live"`
	Unresponsive []string `json:"unresponsive"`
}

// routeStatusPredicate is the route_status filter over the issue aliased i, against the argument
// $parameter (routeStatusArgument): an issue with no route is in no state; every route is unknown
// while the roster gave no answer; otherwise a route is live or holder_unresponsive where the
// argument lists it so, and every other route is no_holder. It parses no route and judges no
// holder: routeStatusRoster lists each route as routeRoster.reach judges it.
func routeStatusPredicate(parameter int) string {
	roster := fmt.Sprintf("$%d::jsonb", parameter)
	return `(i.route is not null and (case
			when not (` + roster + `->>'answered')::boolean then '` + model.RouteUnknown + `'
			when ` + roster + `->'live' ? i.route then '` + model.RouteLive + `'
			when ` + roster + `->'unresponsive' ? i.route then '` + model.RouteHolderUnresponsive + `'
			else '` + model.RouteNoHolder + `' end) = ` + roster + `->>'status')`
}

// routeStatusRoster reads the roster a route_status page is judged against, and answers it with
// its encoding as the statement's argument; the listing fills each row's reach from the same
// roster, so a row's route state is the one its membership was judged by. Where a judged state's
// roster cannot be read or the listener gave no answer, it answers no roster: the listing then
// reads every candidate and judges them as before (finishIssueListing), which refuses only when a
// candidate has a route, and answers an empty or unrouted listing. route_status=unknown reads
// whatever answer is stored. It writes a refusal itself and answers false.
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
		// A route reaches a holder only by naming a listed session or a role a listed session
		// holds, so these are every route reach can judge live or holder_unresponsive.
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
