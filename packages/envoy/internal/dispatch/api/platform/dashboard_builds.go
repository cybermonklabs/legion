package platform

import (
	"context"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

type dashboardBuilds struct {
	Serving string   `json:"serving"`
	Live    []string `json:"live"`
}

func (s *Server) getDashboardBuilds(w http.ResponseWriter, r *http.Request) {
	entries, err := s.liveDashboardEntries(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, dashboardBuilds{Serving: s.Deps.DashboardEntry, Live: entries})
}

func (s *Server) liveDashboardEntries(ctx context.Context) ([]string, error) {
	builds, err := processes.LiveDashboardBuilds(ctx, s.Deps.Store.Pool)
	if err != nil {
		return nil, err
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select entry from dashboard_builds
		where build = any($1::text[]) and entry <> ''
		group by entry
		order by entry collate "C"`, builds)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
