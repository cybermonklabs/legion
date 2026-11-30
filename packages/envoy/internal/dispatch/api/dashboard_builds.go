package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

// dashboardEntryChunk is the path of a dashboard build's entry chunk (`/assets/index-*.js`), which
// a page names its build by and dashboard_builds.entry records.
var dashboardEntryChunk = regexp.MustCompile(contracts.DashboardEntryChunkPattern)

// pageBuildMaxBytes bounds the build a live socket names that retiredBuild reads at all: an entry
// chunk's path is a few dozen bytes, and the request line keeps the same 256 bytes of it.
const pageBuildMaxBytes = 256

// buildRetiredAfter is how long after Dispatch announced that every live server process serves one
// build's commit (server_build_announcements, internal/dispatch/startup) a live socket of another
// build is closed as retired (retiredBuild), so a tab loaded before the release, or before a
// rollback, keeps its socket through the hour after the fleet came to serve one build.
const buildRetiredAfter = time.Hour

// dashboardBuilds is GET /api/v1/dashboard/builds: the entry chunk of the dashboard build this
// process serves ("" when it serves none), and the distinct entry chunks of the builds every live
// server process serves, sorted. A tab offers "A new version is available" only when live names
// exactly one build and it is not the tab's own: while a rolling update or a rollback runs two
// builds, each tab keeps the page it has, since a reload could land on either.
type dashboardBuilds struct {
	Serving string   `json:"serving"`
	Live    []string `json:"live"`
}

// LiveDashboardBuilds is the distinct dashboard builds (routes.DashboardBuild's ids) the live
// server processes serve (processes.Live), in the order Live first names each, and never nil, so a
// query given it binds an empty array rather than SQL null. A process that serves no dashboard
// adds nothing. It lives here rather than in package dashboard, which imports this package through
// routes, so this handler and the boot's prune in cmd/dispatch share it.
func LiveDashboardBuilds(ctx context.Context, db processes.Querier) ([]string, error) {
	live, err := processes.Live(ctx, db)
	if err != nil {
		return nil, err
	}
	builds := make([]string, 0, len(live))
	for _, process := range live {
		if process.DashboardBuild != "" && !slices.Contains(builds, process.DashboardBuild) {
			builds = append(builds, process.DashboardBuild)
		}
	}
	return builds, nil
}

// getDashboardBuilds answers which dashboard builds are being served (liveDashboardEntries).
func (s *server) getDashboardBuilds(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	entries, err := s.liveDashboardEntries(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, dashboardBuilds{Serving: s.deps.DashboardEntry, Live: entries})
}

// liveDashboardEntries is the distinct entry chunks of the dashboard builds the live server
// processes serve, sorted, which /api/v1 answers as `live` and /api/v2 as its items
// (listDashboardBuildsV2). It joins the registry of live server processes (processes.Live,
// heartbeats on the database's clock; LiveDashboardBuilds) to the builds those processes published
// at boot (dashboard_builds, migration 0136) on the build id: a process whose build has no row, or
// a row whose page names no entry chunk, adds nothing.
func (s *server) liveDashboardEntries(ctx context.Context) ([]string, error) {
	builds, err := LiveDashboardBuilds(ctx, s.deps.Store.Pool)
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
	// CollectRows answers a non-nil slice when there are no rows, which keeps "live":[] in the JSON.
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// retiredBuild reports whether a page of build, the entry chunk its live socket names
// (contracts.LiveSocketWebBuildParam), runs a retired build, and answers the entry chunk of the
// live build when it does. A build is retired when the live server processes serve exactly one
// dashboard build (LiveDashboardBuilds) whose entry chunk is another, the latest announcement that
// every live process serves one commit (server_build_announcements) names that build's commit and
// is more than buildRetiredAfter old, and that build first started (dashboard_builds.first_started_at)
// more than buildRetiredAfter ago, every time on the database's clock. The announcement is made once
// the last process of the build before has gone, and again on a rollback, so the hour counts from
// when the fleet came to serve one build, however long the rollout took and however long ago the
// build first served. A value that names no entry chunk - none, an agent's, Vite's dev server's
// build id - or one longer than pageBuildMaxBytes is never retired, and neither is any build while
// two are live, as during a rolling update or a rollback, when a reload could land on either, nor
// one whose commit no announcement names yet.
func (s *server) retiredBuild(ctx context.Context, build string) (live string, retired bool, err error) {
	if len(build) > pageBuildMaxBytes || !dashboardEntryChunk.MatchString(build) {
		return "", false, nil
	}
	builds, err := LiveDashboardBuilds(ctx, s.deps.Store.Pool)
	if err != nil || len(builds) != 1 {
		return "", false, err
	}
	err = s.deps.Store.Pool.QueryRow(ctx, `
		select b.entry,
			b.entry <> '' and b.entry <> $2 and b.commit <> '' and a.commit = b.commit
			and a.announced_at < now() - make_interval(secs => $3)
			and b.first_started_at < now() - make_interval(secs => $3)
		from dashboard_builds b
		cross join lateral (select commit, announced_at from server_build_announcements order by seq desc limit 1) a
		where b.build = $1`, builds[0], build, buildRetiredAfter.Seconds()).Scan(&live, &retired)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return live, retired, err
}
