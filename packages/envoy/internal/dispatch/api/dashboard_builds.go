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
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// dashboardEntryChunk is the path of a dashboard build's entry chunk (`/assets/index-*.js`), which
// a page names its build by and dashboard_builds.entry records.
var dashboardEntryChunk = regexp.MustCompile(contracts.DashboardEntryChunkPattern)

// pageBuildMaxBytes bounds the build a live socket names that retiredBuild reads at all: an entry
// chunk's path is a few dozen bytes, and the request line keeps the same 256 bytes of it.
const pageBuildMaxBytes = 256

// buildRetiredAfter is how long the fleet must have served one dashboard build alone, and that build
// have served since it first started, before a page of another build is retired (retiredBuild): its
// live socket is closed with contracts.LiveSocketBuildRetiredClose, as it opens and, while open, by
// the build watch (runDashboardBuildWatch), and each of its requests is answered 410 BUILD_RETIRED
// (refuseRetiredPage). A tab loaded before a release, before a rollback, or during a rollout
// stopped halfway and undone is told of the one live build at once (update_available) and keeps
// working through the ten minutes after the last process of any other build left. Ten minutes is
// about twice the five to seven minutes a roll of production takes from its first new process to
// the last old one's leaving, so a page loaded from an old process during the roll has the roll
// over again to settle.
const buildRetiredAfter = 10 * time.Minute

// DashboardBuildsChannel is the Postgres channel the registry notifies, with an empty payload, when
// a process of a dashboard build joins it (a registration) or leaves it (a deregistration or the
// prune of a process gone without one), by the triggers on server_processes migration
// 20261217022734 makes. cmd/dispatch hands the shared listener's wake on it to the build watch
// (runDashboardBuildWatch).
const DashboardBuildsChannel = "dispatch_dashboard_builds"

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
func LiveDashboardBuilds(ctx context.Context, db store.Queryer) ([]string, error) {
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

// oneLiveBuild answers the entry chunk of the one dashboard build the live server processes serve
// (the processes whose heartbeat is within processes.LiveWindow, as processes.Live reads them, and
// that serve a dashboard), and how long until that build is past buildRetiredAfter: zero or less
// once it is. It answers ok false while two builds or none are live, as during a rolling update or
// a rollback, when a reload could land on either, and for a live build whose page names no entry
// chunk. The time runs from the latest of the build's first start (dashboard_builds.
// first_started_at) and the last moment any other build was served, every time on the database's
// clock. A build was served at its last start (last_started_at, which a process's boot writes before
// it serves), when a process of it last left the registry (last_live_at, which a delete from
// server_processes stamps, migration 20261130115613: a deregistration, or the prune of a process
// gone without one), and at the last heartbeat of a row of it still in the registry but no longer
// live (a process gone that the prune has not yet deleted). So the bound counts from when the fleet
// last served two builds: the end of a rollout however long it took, a rollback however long ago its
// build first served, and the undo of a rollout stopped halfway, whose pages loaded the build it
// took back. It is one statement, so every request of a page of another build pays one round trip
// and reads the registry and the builds in one snapshot.
func (s *server) oneLiveBuild(ctx context.Context) (entry string, retiresIn time.Duration, ok bool, err error) {
	var seconds float64
	err = s.deps.Store.Pool.QueryRow(ctx, `
		select b.entry, extract(epoch from greatest(
			b.first_started_at,
			(select max(greatest(o.last_started_at, o.last_live_at)) from dashboard_builds o where o.build <> b.build),
			(select max(p.heartbeat_at) from server_processes p where p.dashboard_build <> b.build and p.dashboard_build <> '')
		) + make_interval(secs => $2) - now())::float8
		from dashboard_builds b
		where b.build = (
			select min(dashboard_build) from server_processes
			where heartbeat_at > now() - make_interval(secs => $1) and dashboard_build <> ''
			having count(distinct dashboard_build) = 1)`,
		processes.LiveWindow.Seconds(), buildRetiredAfter.Seconds()).Scan(&entry, &seconds)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && entry == "") {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	return entry, time.Duration(seconds * float64(time.Second)), true, nil
}

// namesEntryChunk reports whether build, the value a page names its build by, names a dashboard
// build's entry chunk (contracts.DashboardEntryChunkPattern) within pageBuildMaxBytes: none, an
// agent's, Vite's dev server's build id, and anything longer is never told of or retired.
func namesEntryChunk(build string) bool {
	return len(build) <= pageBuildMaxBytes && dashboardEntryChunk.MatchString(build)
}

// retiredBuild reports whether a page of build, the entry chunk its live socket or its request
// names (contracts.LiveSocketWebBuildParam, contracts.DispatchWebBuildHeader), runs a retired build,
// and answers the entry chunk of the one live build whenever one is (oneLiveBuild). A build is
// retired when the one live build's entry chunk is another and that build is past
// buildRetiredAfter. A value that names no entry chunk (namesEntryChunk) is never retired, and
// neither is any build while two are live.
func (s *server) retiredBuild(ctx context.Context, build string) (live string, retired bool, err error) {
	if !namesEntryChunk(build) {
		return "", false, nil
	}
	live, retiresIn, ok, err := s.oneLiveBuild(ctx)
	if err != nil || !ok {
		return "", false, err
	}
	return live, live != build && retiresIn <= 0, nil
}

// logRetiredSocket writes the line of a live socket closed because its page's build, build, is
// retired beside the one live build, live: web_build is cut as the request's own line cuts it
// (accesslog.Clip), so the line's bound does not rest on retiredBuild's.
func (s *server) logRetiredSocket(live, build string) {
	s.log().Info("dispatch: live socket closed: its page's build is retired", "live_entry", live, "web_build", accesslog.Clip(build))
}
