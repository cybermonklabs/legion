package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

var dashboardEntryChunk = regexp.MustCompile(contracts.DashboardEntryChunkPattern)

const pageBuildMaxBytes = 256

const buildRetiredAfter = time.Hour

type dashboardBuilds struct {
	Serving string   `json:"serving"`
	Live    []string `json:"live"`
}

type liveDashboardEntry struct {
	Entry      string
	BuildFloor int
}

func (s *server) getDashboardBuilds(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	entries, err := s.liveDashboardEntries(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	live := make([]string, len(entries))
	for index, entry := range entries {
		live[index] = entry.Entry
	}
	WriteJSON(w, http.StatusOK, dashboardBuilds{Serving: s.deps.DashboardEntry, Live: live})
}

func (s *server) liveDashboardEntries(ctx context.Context) ([]liveDashboardEntry, error) {
	builds, err := processes.LiveDashboardBuilds(ctx, s.deps.Store.Pool)
	if err != nil {
		return nil, err
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select entry, min(build_floor) from dashboard_builds
		where build = any($1::text[]) and entry <> ''
		group by entry
		order by entry collate "C"`, builds)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[liveDashboardEntry])
}

func (s *server) retiredBuild(ctx context.Context, build string) (live string, retired bool, err error) {
	if len(build) > pageBuildMaxBytes || !dashboardEntryChunk.MatchString(build) {
		return "", false, nil
	}
	builds, err := processes.LiveDashboardBuilds(ctx, s.deps.Store.Pool)
	if err != nil || len(builds) != 1 {
		return "", false, err
	}
	err = s.deps.Store.Pool.QueryRow(ctx, `
		select b.entry,
			b.entry <> '' and b.entry <> $2
			and b.first_started_at < now() - make_interval(secs => $3)
			and not exists (
				select 1 from dashboard_builds o
				where o.build <> b.build
				  and greatest(o.last_started_at, o.last_live_at) >= now() - make_interval(secs => $3))
			and not exists (
				select 1 from server_processes p
				where p.dashboard_build <> b.build and p.dashboard_build <> ''
				  and p.heartbeat_at >= now() - make_interval(secs => $3))
		from dashboard_builds b
		where b.build = $1`, builds[0], build, buildRetiredAfter.Seconds()).Scan(&live, &retired)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return live, retired, err
}
