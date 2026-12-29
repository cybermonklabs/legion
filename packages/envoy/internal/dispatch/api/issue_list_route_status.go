package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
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

func (s *server) routeStatusRoster(w http.ResponseWriter, r *http.Request, routeStatus string, read listingText, arguments []any) (routeRoster, []byte, bool) {
	roster, rosterErr := s.readListingRoster(r.Context(), routeStatus)
	if !listingRosterJudges(roster, rosterErr, routeStatus) {
		needed := r.Context().Err() != nil
		if !needed {
			if err := s.deps.Store.Pool.QueryRow(r.Context(), read.needsRoster, arguments...).Scan(&needed); err != nil {
				s.writeHandlerError(w, r, err)
				return routeRoster{}, nil, false
			}
		}
		if needed {
			s.admitListingRoster(w, r, roster, rosterErr, routeStatus)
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

func (s *server) boardClaimRoster(w http.ResponseWriter, r *http.Request) (routeRoster, bool) {
	roster, err := s.readRouteRoster(r.Context())
	switch {
	case err != nil:
		s.writeHandlerError(w, r, err)
	case roster.answered:
		return roster, true
	case roster.reason == model.RouteReasonRefilling:
		s.writeEnvoyError(w, r, &envoy.RefillingError{RetryAfter: roster.retryAfter})
	default:
		writeError(w, r, apicode.EnvoyUnavailable,
			"the Envoy listener did not answer, so Dispatch cannot tell which issue claims can be taken")
	}
	return routeRoster{}, false
}

func (r routeRoster) blockingClaimHolders(now time.Time) []string {
	blocked := make([]string, 0, len(r.entries))
	for id, index := range r.entries {
		session := r.sessions[index]
		if !judgeClaim(session.State, session.LastSeen, now).takeable {
			blocked = append(blocked, id)
		}
	}
	return blocked
}
