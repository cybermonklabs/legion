package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) routeStatusRoster(w http.ResponseWriter, r *http.Request, routeStatus string, read ListingText, arguments []any) (core.RouteRoster, []byte, bool) {
	roster, rosterErr := s.ReadListingRoster(r.Context(), routeStatus)
	if !core.ListingRosterJudges(roster, rosterErr, routeStatus) {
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
	argument, err := core.RouteStatusArgumentOf(roster, routeStatus)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return core.RouteRoster{}, nil, false
	}
	return roster, argument, true
}
