package platform

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

var dashboardEntryChunk = regexp.MustCompile(contracts.DashboardEntryChunkPattern)

const pageBuildMaxBytes = 256

const buildRetiredAfter = 10 * time.Minute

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
	routing.WriteJSON(w, http.StatusOK, dashboardBuilds{Serving: s.Deps.DashboardEntry, Live: entries})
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

type BuildRetirement struct {
	Entry     string
	Retired   bool
	Available bool
}

func isDashboardEntry(build string) bool {
	return len(build) <= pageBuildMaxBytes && dashboardEntryChunk.MatchString(build)
}

func (s *Server) RetiredBuild(ctx context.Context, build string) (BuildRetirement, error) {
	if !isDashboardEntry(build) {
		return BuildRetirement{Available: true}, nil
	}
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return BuildRetirement{}, nil
	}
	var verdict BuildRetirement
	err := s.Deps.Store.Pool.QueryRow(ctx, `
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
	).Scan(&verdict.Entry, &verdict.Retired, &verdict.Available)
	return verdict, err
}

type retiredPageVerdictKey struct{}

func writeBuildRetired(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	core.WriteError(w, r, apicode.BuildRetired, "this page runs a version of Dispatch that is retired: reload it to receive updates")
}

func ChecksPageRetirement(route core.ApiRoute) bool {
	return route.Method == http.MethodPost &&
		(route.Pattern == "/api/v1/issues/{key}/messages" ||
			route.Pattern == "/api/v2/issues/{key}/search-intake")
}

func (s *Server) RefuseRetiredPage(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		build := r.Header.Get(contracts.DispatchWebBuildHeader)
		if route.AllowRetiredComposer && (len(r.Header.Values(contracts.DispatchWebBuildHeader)) != 1 ||
			strings.ContainsAny(build, ",?# \t") ||
			slices.Equal(r.Header.Values(contracts.DispatchMessageSourceHeader), []string{contracts.DispatchIssueComposerMessageSource})) {
			next(w, r)
			return
		}
		if !isDashboardEntry(build) || build == s.Deps.DashboardEntry {
			next(w, r)
			return
		}
		retired, checked := r.Context().Value(retiredPageVerdictKey{}).(bool)
		if !checked {
			verdict, err := s.RetiredBuild(r.Context(), build)
			if err != nil {
				s.Log().Warn("dispatch: could not read whether a request's page build is retired", "error", err)
			}
			if err != nil || !verdict.Available {
				w.Header().Set("Cache-Control", "no-store")
				core.WriteError(w, r, apicode.DatabaseUnavailable, "the serving dashboard build could not be verified: retry this request")
				return
			}
			retired = verdict.Retired
			r = r.WithContext(context.WithValue(r.Context(), retiredPageVerdictKey{}, retired))
		}
		if retired {
			writeBuildRetired(w, r)
			return
		}
		next(w, r)
	}
}
