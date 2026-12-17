package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// routeStatusArgument is a page's route_status filter as one statement argument: the state the
// request names and the Envoy roster it is judged against, read once before the statement
// (routeStatusRoster). A page in the one board order cuts itself in SQL with this filter as with
// every other, so it reads the order's index to its limit (routeStatusPredicate).
type routeStatusArgument struct {
	Status       string            `json:"status"`
	Answered     bool              `json:"answered"`
	Live         []string          `json:"live"`
	Unresponsive []string          `json:"unresponsive"`
	Roles        map[string]string `json:"roles"`
}

// routeStatusPredicate is the route_status filter over the issue aliased i, judged as
// routeRoster.reach judges one route, against the argument $parameter (routeStatusArgument): an
// issue with no route is in no state; every route is unknown while the roster gave no answer;
// otherwise a route's holder (a role's holder, or the session it names) is live or
// holder_unresponsive as the roster lists that session, and every other route is no_holder.
func routeStatusPredicate(parameter int) string {
	roster := fmt.Sprintf("$%d::jsonb", parameter)
	holder := `(case when i.route ~ '^role:[a-z0-9-]+$' then ` + roster + `->'roles'->>substr(i.route, 6)
			when i.route ~ '^session:[A-Za-z0-9_-]+$' then substr(i.route, 9) end)`
	return `(i.route is not null and (case
			when not (` + roster + `->>'answered')::boolean then '` + model.RouteUnknown + `'
			when ` + roster + `->'live' ? ` + holder + ` then '` + model.RouteLive + `'
			when ` + roster + `->'unresponsive' ? ` + holder + ` then '` + model.RouteHolderUnresponsive + `'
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
	argument := routeStatusArgument{Status: routeStatus, Answered: roster.answered, Live: []string{}, Unresponsive: []string{}, Roles: roster.holders}
	if argument.Roles == nil {
		argument.Roles = map[string]string{}
	}
	for _, session := range roster.sessions {
		switch session.State {
		case envoy.StateLive:
			argument.Live = append(argument.Live, session.SessionID)
		case envoy.StateUnresponsive:
			argument.Unresponsive = append(argument.Unresponsive, session.SessionID)
		}
	}
	encoded, err := json.Marshal(argument)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, nil, false
	}
	return &roster, encoded, true
}
