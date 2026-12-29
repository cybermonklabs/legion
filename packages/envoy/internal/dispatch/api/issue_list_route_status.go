package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type routeStatusArgument struct {
	Status       string   `json:"status"`
	Answered     bool     `json:"answered"`
	Live         []string `json:"live"`
	Unresponsive []string `json:"unresponsive"`
	Unknown      []string `json:"unknown"`
	// Unlisted is the status of a route whose holder the roster does not name.
	Unlisted string `json:"unlisted"`
}

func routeStatusPredicate(parameter int) string {
	roster := fmt.Sprintf("$%d::jsonb", parameter)
	return `(i.route is not null and (case
			when not (` + roster + `->>'answered')::boolean then '` + model.RouteUnknown + `'
			when ` + roster + `->'unknown' ? i.route then '` + model.RouteUnknown + `'
			when ` + roster + `->'live' ? i.route then '` + model.RouteLive + `'
			when ` + roster + `->'unresponsive' ? i.route then '` + model.RouteHolderUnresponsive + `'
			else ` + roster + `->>'unlisted' end) = ` + roster + `->>'status')`
}

func (s *server) routeStatusRoster(w http.ResponseWriter, r *http.Request, routeStatus string, read listingText, arguments []any) (routeRoster, []byte, bool) {
	roster, ok := s.listingRoster(w, r, routeStatus)
	if !ok {
		return routeRoster{}, nil, false
	}
	if !listingRosterJudges(roster, routeStatus) {
		needed := r.Context().Err() != nil
		if !needed {
			if err := s.deps.Store.Pool.QueryRow(r.Context(), read.needsRoster, arguments...).Scan(&needed); err != nil {
				s.writeHandlerError(w, r, err)
				return routeRoster{}, nil, false
			}
		}
		if needed {
			s.admitListingRoster(w, r, roster, routeStatus)
			return routeRoster{}, nil, false
		}
	}
	argument, err := routeStatusArgumentOf(roster, routeStatus)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return routeRoster{}, nil, false
	}
	return roster, argument, true
}

func routeStatusArgumentOf(roster routeRoster, routeStatus string) ([]byte, error) {
	argument := routeStatusArgument{
		Status: routeStatus, Answered: roster.answered, Live: []string{}, Unresponsive: []string{}, Unknown: []string{},
		Unlisted: roster.unlistedRoute(),
	}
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
			case model.RouteUnknown:
				argument.Unknown = append(argument.Unknown, route)
			}
		}
	}
	return json.Marshal(argument)
}

func (s *server) boardClaimRoster(w http.ResponseWriter, r *http.Request) (routeRoster, bool) {
	roster, err := s.readRouteRosterForViewer(r.Context(), nil)
	switch {
	case err != nil:
		s.writeHandlerError(w, r, err)
	case roster.answered:
		return roster, true
	case roster.reason == model.RouteReasonRefilling:
		writeEnvoyRefilling(w, r, roster.retryAfter)
	default:
		writeError(w, r, apicode.EnvoyUnavailable,
			"the Envoy listener did not answer, so Dispatch cannot tell which issue claims can be taken")
	}
	return routeRoster{}, false
}

// claimFilterArgument is the Board's takeable filter: a claim whose session holder the roster
// lists is takeable unless it is blocked, and one it does not list is takeable only where the
// list shows that such a holder is gone. Listed and Blocked are JSON objects keyed by session ID,
// not arrays: the SQL's `?` finds an object's key by binary search but reads an array from its
// start, once for each claimed issue, and with 1,154 sessions that made claim=takeable slower
// than a page's 300 ms.
type claimFilterArgument struct {
	Listed           map[string]bool `json:"listed"`
	Blocked          map[string]bool `json:"blocked"`
	UnlistedTakeable bool            `json:"unlisted_takeable"`
}

func (r routeRoster) takeableClaimFilter(now time.Time) ([]byte, error) {
	argument := claimFilterArgument{
		Listed: make(map[string]bool, len(r.entries)), Blocked: make(map[string]bool, len(r.entries)),
		UnlistedTakeable: judgeClaim(r.unlisted(), 0, now).takeable,
	}
	for id, index := range r.entries {
		argument.Listed[id] = true
		if !judgeClaim(r.state(id), r.sessions[index].LastSeen, now).takeable {
			argument.Blocked[id] = true
		}
	}
	return json.Marshal(argument)
}
