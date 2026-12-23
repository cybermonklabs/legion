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

// dashboardEntryChunk is the path of a dashboard build's entry chunk (`/assets/index-*.js`), which
// a page names its build by and dashboard_builds.entry records.
var dashboardEntryChunk = regexp.MustCompile(contracts.DashboardEntryChunkPattern)

// pageBuildMaxBytes bounds the build a live socket names that retiredBuild reads at all: an entry
// chunk's path is a few dozen bytes, and the request line keeps the same 256 bytes of it.
const pageBuildMaxBytes = 256

// buildRetiredAfter is how long the fleet must have served one dashboard build alone, and that build
// have served since it first started, before a live socket of a page of another build is closed as
// retired (retiredBuild): a tab loaded before a release, before a rollback, or during a rollout
// stopped halfway and undone keeps its socket through the hour after the last process of any other
// build left.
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
// (listDashboardBuildsV2). It joins the live registry to published dashboard builds
// (dashboard_builds, migration 0136) on the build id: a process whose build has no row, or a row
// whose page names no entry chunk, adds nothing.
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
	// CollectRows answers a non-nil slice when there are no rows, which keeps "live":[] in the JSON.
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// retiredBuild reports whether a page of build, the entry chunk its live socket names
// (contracts.LiveSocketWebBuildParam), runs a retired build, and answers the entry chunk of the
// live build when it does. A build is retired when the live server processes serve exactly one
// dashboard build (processes.LiveDashboardBuilds) whose entry chunk is another, that build first
// served (dashboard_builds.first_started_at) more than buildRetiredAfter ago, and no other build
// has a recent start, departure or heartbeat, every time on the database's clock. The last start
// (last_started_at) is renewed at publication as well as registration. A registry delete stamps
// the departure (last_live_at, migration 20261130115613): the process deregistered, or the registry
// pruned its row. A lapsed process whose row still exists is counted at its last heartbeat.
// The hour counts from when the fleet last served two builds: the end of a
// rollout however long it took, a rollback however long ago its build first served, and the undo of
// a rollout stopped halfway, whose pages loaded the build it took back. A value that names no entry
// chunk - none, an agent's, Vite's dev server's build id - or one longer than pageBuildMaxBytes is
// never retired, and neither is any build while two are live, as during a rolling update or a
// rollback, when a reload could land on either.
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
