package lists

import (
	"net/http"

	"encoding/json"
	"fmt"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) routeStatusRoster(w http.ResponseWriter, r *http.Request, routeStatus string, read ListingText, arguments []any) (core.RouteRoster, []byte, bool) {
	roster, rosterErr := s.ReadListingRoster(r.Context(), routeStatus)
	if !ListingRosterJudges(roster, rosterErr, routeStatus) {
		needed := r.Context().Err() != nil
		if !needed {
			if err := s.Deps.Store.Pool.QueryRow(r.Context(), read.needsRoster, arguments...).Scan(&needed); err != nil {
				s.WriteHandlerError(w, r, err)
				return core.RouteRoster{}, nil, false
			}
		}
		if needed {
			s.AdmitListingRoster(w, r, roster, rosterErr, routeStatus)
			return core.RouteRoster{}, nil, false
		}
	}
	argument, err := RouteStatusArgumentOf(roster, routeStatus)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return core.RouteRoster{}, nil, false
	}
	return roster, argument, true
}

type routeStatusArgument struct {
	Status       string   `json:"status"`
	Answered     bool     `json:"answered"`
	Live         []string `json:"live"`
	Unresponsive []string `json:"unresponsive"`
	Unknown      []string `json:"unknown"`
}

func RouteStatusPredicate(parameter int) string {
	roster := fmt.Sprintf("$%d::jsonb", parameter)
	return `(i.route is not null and (case
			when not (` + roster + `->>'answered')::boolean or ` + roster + `->'unknown' ? i.route then '` + model.RouteUnknown + `'
			when ` + roster + `->'live' ? i.route then '` + model.RouteLive + `'
			when ` + roster + `->'unresponsive' ? i.route then '` + model.RouteHolderUnresponsive + `'
			else '` + model.RouteNoHolder + `' end) = ` + roster + `->>'status')`
}

func RouteStatusArgumentOf(roster core.RouteRoster, routeStatus string) ([]byte, error) {
	argument := routeStatusArgument{
		Status: routeStatus, Answered: roster.Answered, Live: []string{}, Unresponsive: []string{}, Unknown: []string{},
	}
	if roster.Answered {
		for _, role := range roster.Unreadable {
			argument.Unknown = append(argument.Unknown, "role:"+role)
		}
		reachable := make([]string, 0, len(roster.Sessions)+len(roster.Holders))
		for _, session := range roster.Sessions {
			reachable = append(reachable, "session:"+session.SessionID)
		}
		for role := range roster.Holders {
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

func (s *Server) boardClaimRoster(w http.ResponseWriter, r *http.Request, seesEach bool) (core.RouteRoster, bool) {
	roster, err := s.ReadRouteRosterOnArrival(r.Context())
	if err == nil && seesEach {
		roster, err = s.SeeEveryAgent(r.Context(), roster)
	}
	switch {
	case err != nil:
		s.WriteHandlerError(w, r, err)
	case roster.Answered:
		return roster, true
	case roster.Reason == model.RouteReasonRefilling:
		core.WriteEnvoyRefilling(w, r, roster.RetryAfter)
	default:
		accesslog.ClosedByClient(w, roster.Err)
		core.WriteError(w, r, apicode.EnvoyUnavailable,
			"the Envoy listener did not answer, so Dispatch cannot tell which issue claims can be taken")
	}
	return core.RouteRoster{}, false
}
