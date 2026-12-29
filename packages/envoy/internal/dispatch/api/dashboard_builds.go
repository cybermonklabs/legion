package api

import (
	"context"
	"net/http"
	"regexp"
	"slices"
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

type buildRetirement struct {
	entry     string
	retired   bool
	available bool
}

func isDashboardEntry(build string) bool {
	return len(build) <= pageBuildMaxBytes && dashboardEntryChunk.MatchString(build)
}

func (s *server) retiredBuild(ctx context.Context, build string) (buildRetirement, error) {
	if !isDashboardEntry(build) {
		return buildRetirement{available: true}, nil
	}
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return buildRetirement{}, nil
	}
	var verdict buildRetirement
	// Publishing assets renews last_started_at for retention. Only serving evidence can
	// extend the retirement window.
	err := s.deps.Store.Pool.QueryRow(ctx, `
		with live as (
			select count(distinct dashboard_build) as builds, min(dashboard_build) as build
			from server_processes
			where heartbeat_at > now() - make_interval(secs => $3) and dashboard_build <> ''
		)
		select coalesce(b.entry, ''),
			coalesce(b.entry <> '' and b.entry <> $1 and greatest(
				b.first_started_at,
				(select max(o.last_live_at) from dashboard_builds o where o.build <> b.build),
				(select max(p.heartbeat_at) from server_processes p
				 where p.dashboard_build <> b.build and p.dashboard_build <> '')
			) <= now() - make_interval(secs => $2), false),
			live.builds > 1 or coalesce(b.entry <> '', false)
		from live
		left join dashboard_builds b on live.builds = 1 and live.build = b.build`,
		build, buildRetiredAfter.Seconds(), processes.LiveWindow.Seconds(),
	).Scan(&verdict.entry, &verdict.retired, &verdict.available)
	return verdict, err
}

type retiredPageVerdictKey struct{}

func (s *server) refuseRetiredPage(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		build := r.Header.Get(contracts.DispatchWebBuildHeader)
		composer := route.ref == routePostV1IssuesKeyMessages &&
			slices.Equal(r.Header.Values(contracts.DispatchMessageSourceHeader), []string{contracts.DispatchIssueComposerMessageSource})
		if !isDashboardEntry(build) || build == s.deps.DashboardEntry || composer {
			next(w, r)
			return
		}
		retired, checked := r.Context().Value(retiredPageVerdictKey{}).(bool)
		if !checked {
			verdict, err := s.retiredBuild(r.Context(), build)
			if err != nil {
				s.log().Warn("dispatch: could not read whether a request's page build is retired", "error", err)
			}
			if err != nil || !verdict.available {
				w.Header().Set("Cache-Control", "no-store")
				writeError(w, r, apicode.DatabaseUnavailable, "the serving dashboard build could not be verified: retry this request")
				return
			}
			retired = verdict.retired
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
