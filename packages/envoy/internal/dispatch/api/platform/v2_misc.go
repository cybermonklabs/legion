package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type dashboardBuildsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type dashboardBuildV2 struct {
	Entry   string `json:"entry"`
	Serving bool   `json:"serving"`
}

func (s *Server) listDashboardBuildsV2(w http.ResponseWriter, r *http.Request) {
	entries, err := s.liveDashboardEntries(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	builds := make([]dashboardBuildV2, len(entries))
	for index, entry := range entries {
		builds[index] = dashboardBuildV2{Entry: entry, Serving: entry == s.Deps.DashboardEntry}
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(builds, core.V2Query[dashboardBuildsV2Query](r).PageQuery))
}
