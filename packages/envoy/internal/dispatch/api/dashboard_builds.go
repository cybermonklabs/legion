package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

var dashboardEntryChunk = regexp.MustCompile(contracts.DashboardEntryChunkPattern)

const pageBuildMaxBytes = 256

const buildRetiredAfter = 10 * time.Minute

type dashboardBuilds struct {
	Serving string   `json:"serving"`
	Live    []string `json:"live"`
}

func (s *server) getDashboardBuilds(w http.ResponseWriter, r *http.Request) {
	entries, err := s.liveDashboardEntries(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, dashboardBuilds{Serving: s.deps.DashboardEntry, Live: entries})
}

func (s *server) liveDashboardEntries(ctx context.Context) ([]string, error) {
	builds, err := processes.LiveDashboardBuilds(ctx, s.deps.Store.Pool)
	if err != nil {
		return nil, err
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select entry from dashboard_builds
		where build = any($1::text[]) and entry <> ''
		group by entry
		order by entry collate "C"`, builds)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *server) retiredBuild(ctx context.Context, build string) (live string, retired bool, err error) {
	if len(build) > pageBuildMaxBytes || !dashboardEntryChunk.MatchString(build) {
		return "", false, nil
	}
	err = s.deps.Store.Pool.QueryRow(ctx, `
		select b.entry,
			b.entry <> '' and b.entry <> $1
			and greatest(
				b.first_started_at,
				(select max(greatest(o.last_started_at, o.last_live_at))
				 from dashboard_builds o where o.build <> b.build),
				(select max(p.heartbeat_at) from server_processes p
				 where p.dashboard_build <> b.build and p.dashboard_build <> '')
			) <= now() - make_interval(secs => $2)
		from dashboard_builds b
		where b.build = (
			select min(p.dashboard_build) from server_processes p
			where p.heartbeat_at > now() - make_interval(secs => $3) and p.dashboard_build <> ''
			having count(distinct p.dashboard_build) = 1
		)`, build, buildRetiredAfter.Seconds(), processes.LiveWindow.Seconds()).Scan(&live, &retired)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return live, retired, err
}

type retiredPageVerdictKey struct{}

func (s *server) refuseRetiredPage(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		build := r.Header.Get(contracts.DispatchWebBuildHeader)
		if build == "" || build == s.deps.DashboardEntry || s.deps.Store == nil {
			next(w, r)
			return
		}
		retired, checked := r.Context().Value(retiredPageVerdictKey{}).(bool)
		if !checked {
			_, judged, err := s.retiredBuild(r.Context(), build)
			if err != nil {
				s.log().Warn("dispatch: could not read whether a request's page build is retired", "error", err)
			}
			retired = err == nil && judged
			r = r.WithContext(context.WithValue(r.Context(), retiredPageVerdictKey{}, retired))
		}
		if retired {
			w.Header().Set("Cache-Control", "no-store")
			writeError(w, r, apicode.BuildRetired, "this page runs a version of Dispatch that is retired: reload it to receive updates")
			return
		}
		next(w, r)
	}
}
