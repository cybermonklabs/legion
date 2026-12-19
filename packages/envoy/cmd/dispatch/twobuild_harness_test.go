// Two builds of Dispatch serving one Postgres and one NATS at once, which is what a rolling release
// runs: the build that serves now (the previous build) and the build that rolls in beside it (this
// tree). Each row starts one envoy-dispatch of each build, on one database at this tree's schema
// that the builds migrated in production's order over rows the previous build wrote through its
// own API between its migrations and this tree's (laneDatabase, seedThroughTheEarlierBuild in
// twobuild_seed_test.go: the previous build boots on it, which is the SQL half of the rule in
// internal/dispatch/store/README.md) and one NATS server, with one signing key, and drives the
// surface the other build's clients use: the CLI
// (twobuild_cli_test.go), the stored documents and the document
// socket (twobuild_documents_test.go), the messages and subscription settings on the bus
// (twobuild_messages_test.go), what the page admission does while the previous build's process
// is live and once it has left the registry (twobuild_transition_test.go), what the previous
// build does with a read-only personal token this tree mints (twobuild_read_token_test.go), the
// routes a personal token holding p0 keeps on each build (twobuild_p0_token_test.go), the
// block rows each build writes for a comment or a message whose body starts with U+FEFF
// (twobuild_item_blocks_test.go), and the board moves between equal neighbours beside a release
// that takes its project's rank lock first (twobuild_ranks_across_projects_test.go). This file is
// the harness every twobuild_*_test.go starts its builds with.
//
// The previous build is a directory packages/envoy/scripts/build-dispatch-build.sh writes, named by
// DISPATCH_PREVIOUS_BUILD. The suite skips only when that variable is unset; a directory it names
// that lacks a part fails the suite, naming the parts it lacks. One row of the transition file
// runs another earlier build instead, the first-rollout build named by
// DISPATCH_FIRST_ROLLOUT_BUILD, on the same terms, and fails when that build is of another commit
// than firstRolloutRelease; the rows of twobuild_ranks_across_projects_test.go run the rank-first
// build named by DISPATCH_RANK_FIRST_BUILD the same way, held to rankFirstRelease. The current
// side is this tree: its server from cmdtest.BuildStamped, or from cmdtest.Build where the earlier
// build is this tree's commit (newTwoBuildsOf), its CLI bundled by build-dispatch-cli.sh, its
// corpus read from the working tree. Where a Bazel target declares them (twoBuildCurrentSource),
// the current side's servers, CLI and commit are the target's, and no row reads the checkout or
// git.
//
// An explicit supersede run (twobuild_supersede_fixture_test.go) names a fixture of a superseded
// migration L and the migration N that supersedes it, with DISPATCH_SUPERSEDE_MANIFEST,
// DISPATCH_SUPERSEDE_BUILDS and DISPATCH_SUPERSEDE_HISTORY: then DISPATCH_PREVIOUS_BUILD must be
// that fixture's landed build, the base's server holding L and not N, and the lane's database is
// prepared in the selected history before either build boots on it (supersedeLaneDatabase). The
// first-rollout and rank-first builds keep their own builds and the lane's ordinary preparation in
// such a run too.
//
// The suite has its own build tag, twobuild, and its own targets
// (//packages/envoy/cmd/dispatch:dispatch_twobuild_*_test, packages/envoy/scripts/defs.bzl's
// dispatch_build_test), for the reason the multiprocess suite has its own: a row waits for durable
// hand-overs and settings polls, tens of seconds each. The cacheable targets hold their earlier
// builds as Bazel outputs: the pinned releases, each built from its commit
// (dispatch_release_build), or this tree's own (dispatch_tree_build). The newest-release target
// prepares its earlier build itself (packages/envoy/scripts/dispatch-build-prepare.sh), from a
// verified cache entry of the commit where the leg restored one; the supersede targets hold theirs
// as Bazel outputs but read the checkout, so they are not cacheable. This file carries no tag:
// the task progress rollout rows (twobuild_task_progress_test.go, under the tag taskprogressroll)
// start their two builds with the same harness, so every build of the package's tests compiles it,
// the untagged one with no caller, as block_index_lease_test.go is compiled for its two tags.
// It holds no test, so it adds none to any tag's filter.
//
// Rows normally call t.Parallel first. They resolve every shared database template before
// reserving with dispatchSlots.reserve the maximum number of Dispatch processes they run at
// once, and reserve before the first such process starts. A row that runs only one process at
// a time needs no reservation. A row with a documented reason to run alone keeps that ordering.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ───── the previous build ───────────────────────────────────────────────────

// previousBuildVariable names the directory build-dispatch-build.sh wrote for the previous build.
const previousBuildVariable = "DISPATCH_PREVIOUS_BUILD"

// firstRolloutBuildVariable names the directory build-dispatch-build.sh wrote for the first-rollout
// build, firstRolloutRelease, which TestThisBuildsPageTurnsWritableOnceThePreviousBuildsProcessLeavesTheFleet
// runs as its earlier build.
const firstRolloutBuildVariable = "DISPATCH_FIRST_ROLLOUT_BUILD"

// firstRolloutRelease is the commit of the first-rollout build, the release tagged
// legion-envoy-v30.20.2. It is the newest release before the fleet columns (migration
// 20261101030537_server_processes_schema), which legion-envoy-v30.21.0 is the first to carry and
// to register its schema numbers in (cybermonklabs/legion#2461): a process of it reads as version
// 0 in the fleet, which is the first rollout of those numbers. The tag is lightweight, and a
// lightweight tag can be moved, so the pin is the commit. Two other places hold the same commit:
// FIRST_ROLLOUT_COMMIT in packages/envoy/scripts/dispatch-build-pins.txt, which
// packages/dispatch/e2e/cross-build-run.sh gives the browser run against the first-rollout build
// as DISPATCH_E2E_FIRST_ROLLOUT_COMMIT, and the pin of
// packages/dispatch/e2e/__tests__/first-rollout.test.ts.
const firstRolloutRelease = "edb69e0d7588ec037847182e74a04a343a0664c9"

// rankFirstBuildVariable names the directory build-dispatch-build.sh wrote for the rank-first
// build, rankFirstRelease, which the rows of twobuild_ranks_across_projects_test.go run as their
// earlier build.
const rankFirstBuildVariable = "DISPATCH_RANK_FIRST_BUILD"

// rankFirstRelease is the commit of the rank-first build, the release tagged
// legion-envoy-v35.129.0: it takes its project's board rank lock before the issues' owner locks,
// and registers no rank lock order (processes.RankLockOrder). The tag is lightweight and can be
// moved, so the pin is the commit. RANK_FIRST_COMMIT in
// packages/envoy/scripts/dispatch-build-pins.txt, which the target that runs those rows prepares
// the build from, holds the same commit.
const rankFirstRelease = "4cf2bd80d2bb68ead8850588867fa1cc707a0461"

// previousBuild is the directory of the previous build and the commit it was built from, and, in
// an explicit supersede run, the fixture whose landed build it is (supersedeSelection): nil for an
// ordinary previous build and for the first-rollout and rank-first builds in every run.
type previousBuild struct {
	dir       string
	commit    string
	variable  string
	supersede *supersedeSelection
}

// openPreviousBuild reads DISPATCH_PREVIOUS_BUILD, openFirstRolloutBuild
// DISPATCH_FIRST_ROLLOUT_BUILD and openRankFirstBuild DISPATCH_RANK_FIRST_BUILD (openBuild). In an
// explicit supersede run the previous build must be named, and must be the selected fixture's
// landed build (SupersedeFixture.VerifyBuild): an unset one fails the row there rather than
// skipping it, so no fixture run passes with the suite skipped.
func openPreviousBuild(t *testing.T) previousBuild {
	t.Helper()
	selection := selectedSupersede(t)
	if selection != nil {
		if dir, set := os.LookupEnv(previousBuildVariable); !set || dir == "" {
			t.Fatalf("%s=%s selects the supersede fixture %s, and %s names no build: an explicit supersede run names the fixture's landed build there, %s",
				supersedeManifestVariable, selection.manifest, selection.fixture.ID, previousBuildVariable, selection.path(pgmigratetest.SupersedeLanded))
		}
	}
	build := openBuild(t, previousBuildVariable, "--previous-release")
	if selection != nil {
		if selection.previousErr != nil {
			t.Fatalf("%s=%s is not the landed build of the supersede fixture %s (%s=%s): %v",
				previousBuildVariable, build.dir, selection.fixture.ID, supersedeManifestVariable, selection.manifest, selection.previousErr)
		}
		build.supersede = selection
	}
	return build
}

// openFirstRolloutBuild and openRankFirstBuild also fail the test when the build's COMMIT is
// another commit than its pin, firstRolloutRelease or rankFirstRelease, before any server starts
// (openPinnedBuild).
func openFirstRolloutBuild(t *testing.T) previousBuild {
	t.Helper()
	return openPinnedBuild(t, firstRolloutBuildVariable, firstRolloutRelease, "first-rollout", "firstRolloutRelease")
}

func openRankFirstBuild(t *testing.T) previousBuild {
	t.Helper()
	return openPinnedBuild(t, rankFirstBuildVariable, rankFirstRelease, "rank-first", "rankFirstRelease")
}

// openPinnedBuild reads the build variable names (openBuild), and fails the test when its COMMIT
// is another commit than release: the commit of the build what, which the constant pin holds.
func openPinnedBuild(t *testing.T, variable, release, what, pin string) previousBuild {
	t.Helper()
	buildArguments := "--commit " + release
	build := openBuild(t, variable, buildArguments)
	if build.commit != release {
		t.Fatalf("%s=%s is a build of commit %s, but the %s build is commit %s (%s). Build it again with packages/envoy/scripts/build-dispatch-build.sh %s --out <dir>.",
			variable, build.dir, build.commit, what, release, pin, buildArguments)
	}
	return build
}

// openBuild reads the build the variable names. It skips the test when the variable is unset,
// naming the build-dispatch-build.sh arguments that build it, and fails it when the directory the
// variable names lacks any part a row reads.
func openBuild(t *testing.T, variable, buildArguments string) previousBuild {
	t.Helper()
	dir, set := os.LookupEnv(variable)
	if !set {
		t.Skipf("%s is unset. Build it with packages/envoy/scripts/build-dispatch-build.sh %s --out <dir>, then set %s=<dir>.",
			variable, buildArguments, variable)
	}
	if dir == "" {
		t.Fatalf("%s is set but empty. Set it to the directory build-dispatch-build.sh wrote.", variable)
	}
	var missing []string
	// The parts are the server parts a supersede fixture's server variant holds too
	// (pgmigratetest.SupersedeServerParts): each a file, or, with a trailing "/", a directory that
	// holds at least one entry.
	for _, part := range pgmigratetest.SupersedeServerParts {
		name, isDir := strings.CutSuffix(part, "/")
		info, err := os.Stat(filepath.Join(dir, name))
		switch {
		case err != nil:
			missing = append(missing, name)
		case isDir && !info.IsDir(), !isDir && info.IsDir():
			missing = append(missing, name+" (wrong kind of file)")
		case isDir:
			if entries, err := os.ReadDir(filepath.Join(dir, name)); err != nil || len(entries) == 0 {
				missing = append(missing, name+" (empty)")
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("%s=%s is not a complete build. It has no %s. Build it again with packages/envoy/scripts/build-dispatch-build.sh %s.",
			variable, dir, strings.Join(missing, ", "), buildArguments)
	}
	commit, err := os.ReadFile(filepath.Join(dir, "COMMIT"))
	if err != nil {
		t.Fatalf("read the previous build's COMMIT: %v", err)
	}
	return previousBuild{dir: dir, commit: strings.TrimSpace(string(commit)), variable: variable}
}

func (b previousBuild) path(parts ...string) string {
	return filepath.Join(append([]string{b.dir}, parts...)...)
}

// laneKey names the lane's database for b and its owner lock probe's answer: b's directory and,
// in an explicit supersede run, the fixture, its history and its builds (supersedeSelection.key),
// so no template or answer of one fixture, history or build is another's.
func (b previousBuild) laneKey() string {
	key := "two builds after " + b.dir
	if b.supersede != nil {
		key += " on " + b.supersede.key()
	}
	return key
}

// ───── the two builds ───────────────────────────────────────────────────────

// twoBuilds is one process of each build on one database and one NATS server: a is the previous
// build's, b is this tree's.
type twoBuilds struct {
	*dispatchPair
	build previousBuild
	// executable is this tree's server: the stamped ordinary build, or, where build is this
	// checkout's commit, the unstamped same-source control (newTwoBuildsOf). Lane setup uses its
	// own unstamped migration-order control.
	executable twoBuildExecutable
}

// newTwoBuilds opens the previous build, the database and the NATS server, and starts nothing.
// newFirstRolloutBuilds is the same with the first-rollout build as the earlier one, and
// newRankFirstBuilds with the rank-first build.
func newTwoBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	return newTwoBuildsOf(t, openPreviousBuild(t))
}

func newFirstRolloutBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	return newTwoBuildsOf(t, openFirstRolloutBuild(t))
}

func newRankFirstBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	return newTwoBuildsOf(t, openRankFirstBuild(t))
}

// newTwoBuildsOf's pair runs on the lane's database for build (laneDatabaseAfter), and fails the
// test unless the application the lane boots first booted on it first (requireEarlierBuildFirst).
func newTwoBuildsOf(t *testing.T, build previousBuild) *twoBuilds {
	t.Helper()
	current := currentExecutableBeside(t, build)
	b := &twoBuilds{dispatchPair: newPairOn(t, laneDatabaseAfter(t, build)), build: build,
		executable: current}
	requireEarlierBuildFirst(t, b)
	return b
}

// currentExecutableBeside is this tree's server for a pair with build. It carries the commit of
// this tree's current side (twoBuildCurrentSource: the checkout's, or the one the Bazel target
// declares) unless build is that commit, as in dispatch_twobuild_same_test: stamped, both servers
// register one commit, each would count the other as its own build (docs' tick.AnotherBuild
// compares those commits), and the pair would run none of the paths only a roll reaches. There it
// is the unstamped same-source control, whose empty commit keeps the two servers two builds; its
// binary keeps its current-build receipt, and its records name the control.
func currentExecutableBeside(t *testing.T, build previousBuild) twoBuildExecutable {
	t.Helper()
	if _, commit := twoBuildCurrentSource(t); build.commit != commit {
		return currentTwoBuildExecutable(t)
	}
	current := unstampedTwoBuildExecutable(t, "same-source-pair")
	keepTwoBuildCurrentBuild(t, "envoy-dispatch", current.path, twoBuildServerBuilder("cmdtest.Build"), current.input.Directory, current.input.CheckoutCommit)
	return current
}

// laneDatabaseAfter is the lane's database for build, the earlier side: what each row of build and
// its owner lock probe run on. For an explicit supersede run's landed build it is prepared in the
// fixture's history (supersedeLaneDatabase); for every other build, the first-rollout build among
// them, in production's order (laneDatabase). It keeps this tree's migration-order control
// unstamped: the lane page must distinguish an earlier-first boot even when the earlier build is
// this checkout's own build.
func laneDatabaseAfter(t *testing.T, build previousBuild) *store.Store {
	t.Helper()
	later := unstampedTwoBuildExecutable(t, "migration-order")
	if build.supersede != nil {
		return supersedeLaneDatabase(t, build, later)
	}
	return laneDatabase(t, build.laneKey(), build.executable(), later)
}

// laneDatabase is the database a row's two builds share: a clone of a template made once per key
// in the test binary, in production's order, over rows the earlier build wrote. The earlier build
// migrates the empty database, as the release before this tree migrated production's, and writes
// rows through its own API (seedThroughTheEarlierBuild); the later one then migrates it forward
// over those rows, as a rollout does (migrateInOrderOverSeededRows), so the earlier build boots on
// what production would hold, and every row of the suite runs over the seeded rows. A database the
// later build migrated from empty, as storetest.Open's is for this tree, records the later
// build's text of every migration as applied, which an earlier build that judges the applied text
// refuses wherever the later one edits a migration it holds: the lane would be red for every pull
// request that edits a shipped migration, its replaces line in place
// (TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration, which runs
// this function with such a pair). The arrival mark a boot of a build before the owner lock stamps
// (owner_lock_legacy_mark) is cleared after the boots, as every test database starts without one.
func laneDatabase(t *testing.T, key string, earlier, later twoBuildExecutable) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, key, func(url string) error {
		migrateInOrderOverSeededRows(t, url, earlier, later)
		ctx := context.Background()
		config, err := store.ConnConfig(url)
		if err != nil {
			return err
		}
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close(ctx) }()
		_, err = conn.Exec(ctx, "delete from owner_lock_legacy_mark")
		return err
	})
}

// lanePageEntry is the entry chunk of lanePage, the dashboard every process laneBoots starts
// serves.
const lanePageEntry = "/assets/index-twobuild-lane.js"

// migrateInOrder boots each of binaries in turn alone on the database url names (laneBoots), and
// stops it as a deploy does once it serves: the first migrates the empty database, as a release
// before this one migrated production's, and each after it migrates the database forward, as each
// rollout does. It writes no row of its own, so the database holds only what the binaries' boots
// write; the lane's database is migrateInOrderOverSeededRows', which carries the earlier build's
// seeded rows.
func migrateInOrder(t *testing.T, url string, binaries ...twoBuildExecutable) {
	t.Helper()
	boot := laneBoots(t, url)
	for _, binary := range binaries {
		stop(t, boot(binary))
	}
}

// migrateInOrderOverSeededRows is migrateInOrder of earlier and then later, with the earlier build
// writing rows through its own API before it stops (seedThroughTheEarlierBuild): the later build's
// migrations then run over those rows, as a rollout's run over what production holds.
func migrateInOrderOverSeededRows(t *testing.T, url string, earlier, later twoBuildExecutable) {
	t.Helper()
	boot := laneBoots(t, url)
	process := boot(earlier)
	seedThroughTheEarlierBuild(t, process, url)
	stop(t, process)
	stop(t, boot(later))
}

// laneBoots answers a start of one binary alone on the database url names, which returns once the
// process serves; every process it starts shares one NATS server of its own and one signing key.
// Each process deregisters as it stops, so none counts in a later process's fleet. Each serves one
// dashboard, lanePage, and publishes it at boot, as every release's process does: the database's
// row of that page (dashboard_builds) keeps the commit of the process that published it first,
// since a later publish of the same page renews only its last start (requireEarlierBuildFirst
// reads it). The page is no build a row starts, so no row's process serves it and no row reads it.
func laneBoots(t *testing.T, url string) func(binary twoBuildExecutable) *dispatchProcess {
	t.Helper()
	_, nats := multiprocessNATS(t)
	page := lanePage(t)
	return func(binary twoBuildExecutable) *dispatchProcess {
		t.Helper()
		p := binary.start(t, url, dispatchOptions{NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey, WebDist: page})
		waitTwoBuildHealthy(t, p)
		return p
	}
}

// lanePage writes the web dist laneBoots' processes serve: an index.html that names
// lanePageEntry, and that file.
func lanePage(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	entry := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(lanePageEntry, "/")))
	if err := os.MkdirAll(filepath.Dir(entry), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry, []byte("// the two-build lane's page\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	page := `<!doctype html><script type="module" src="` + lanePageEntry + `"></script>` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// requireEarlierBuildFirst fails the test unless the application b's lane boots first booted first
// on b's database: b's earlier build, before this tree, which is production's order and the order
// of an explicit supersede run's before-l history, whose landed build boots first; or this tree,
// before the landed build, in such a run's from-empty history, whose head boots first. The
// database's row of lanePage keeps the commit of the first process that published it (laneBoots),
// and of the two only the earlier build's binary carries a commit (build-dispatch-build.sh stamps
// it, and the supersede-fixture command stamps a landed build with the base, which VerifyBuild
// holds its COMMIT to; cmdtest.Build stamps none). A database the earlier build never booted on, as
// storetest.Open's, holds no such row, and one this tree booted first names the empty commit.
func requireEarlierBuildFirst(t *testing.T, b *twoBuilds) {
	t.Helper()
	want, first, order := b.build.commit, "the "+b.previousName(), "the build that boots first in production's order (laneDatabase)"
	if s := b.build.supersede; s != nil {
		order = "the application the supersede fixture's " + s.history + " history boots first (supersedeLaneDatabase)"
		if s.history == pgmigratetest.SupersedeFromEmpty {
			want, first = "", "the "+b.currentName()+", whose cmdtest.Build stamps no commit"
		}
	}
	var commits []string
	if err := b.database.Pool.QueryRow(context.Background(),
		"select coalesce(array_agg(commit order by commit), '{}') from dashboard_builds where entry = $1", lanePageEntry).Scan(&commits); err != nil {
		t.Fatalf("read which build published the lane's page first: %v", err)
	}
	if len(commits) != 1 || commits[0] != want {
		t.Fatalf("the database the rows run on was not migrated first by %s: its rows of the lane's page (%s in dashboard_builds) name the commits %q; want exactly %q, %s",
			first, lanePageEntry, commits, want, order)
	}
}

// options is what both builds' processes start with: the pair's NATS, the one signing key, and env.
func (b *twoBuilds) options(env map[string]string) dispatchOptions {
	return dispatchOptions{NATSURL: b.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env}
}

// startPrevious starts a process of the previous build, its own web app served, and returns once it
// answers /healthz. It serves on the socket the test holds, as the current build does
// (startDispatchProcessWith): every build this suite runs serves an inherited DISPATCH_LISTEN_FD,
// the first-rollout build, the oldest, among them. A port the test let go of for the process to
// bind would be any program's to take first, and the start would fail on `address already in use`.
func (b *twoBuilds) startPrevious(t *testing.T, env map[string]string) *dispatchProcess {
	t.Helper()
	options := b.options(env)
	options.WebDist = b.build.path("web")
	b.a = b.build.executable().start(t, b.databaseURL(t), options)
	waitTwoBuildHealthy(t, b.a)
	return b.a
}

// startCurrent starts a process of this tree and returns once it answers /healthz.
func (b *twoBuilds) startCurrent(t *testing.T, env map[string]string) *dispatchProcess {
	t.Helper()
	b.b = b.executable.start(t, b.databaseURL(t), b.options(env))
	waitTwoBuildHealthy(t, b.b)
	return b.b
}

func (b *twoBuilds) previous() *dispatchProcess { return b.a }
func (b *twoBuilds) current() *dispatchProcess  { return b.b }

// buildName is what a failure calls a process: which build it runs.
func (b *twoBuilds) buildName(p *dispatchProcess) string {
	if p == b.a {
		return b.previousName()
	}
	return b.currentName()
}

// previousName and currentName are what a failure calls each build.
func (b *twoBuilds) previousName() string {
	return "previous build (" + shortCommit(b.build.commit) + ")"
}

func (b *twoBuilds) currentName() string { return "current build" }

func shortCommit(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}

// getJSON reads path from p as the test's login and decodes it into into.
func getJSON(t *testing.T, p *dispatchProcess, path string, into any) []byte {
	t.Helper()
	answer := p.call(t, http.MethodGet, path, "", http.StatusOK)
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			t.Fatalf("decode GET %s: %v: %s", path, err, answer)
		}
	}
	return answer
}

// jsonBody is value as a request body.
func jsonBody(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode a request body: %v", err)
	}
	return string(body)
}

// ───── the previous build's owner lock protocol ─────────────────────────────

// registeredOwnerLockProtocol waits for the one server process database's registry
// holds (server_processes) and answers the owner lock protocol it registered with
// (owner_lock_protocol: store.OwnerLockProtocol for this tree, 0, the column's default, for a build
// before the owner lock, which writes no such column). process is that process, and name what a
// failure calls it. The read polls, since a build may serve a moment before its registration
// commits. It fails the test when the registry holds more than one process, when process exits
// before its row reads, or when the wait gives up.
func registeredOwnerLockProtocol(t *testing.T, database *store.Store, process *dispatchProcess, name string) int {
	t.Helper()
	registered := testwait.Until(t, "the "+name+" to register its server process", func() (withOutput[[]int], bool) {
		rows, err := database.Pool.Query(context.Background(), `select owner_lock_protocol from server_processes`)
		if err != nil {
			t.Fatalf("read the registered server processes: %v", err)
		}
		protocols, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			t.Fatalf("read the registered server processes: %v", err)
		}
		if len(protocols) > 1 {
			t.Fatalf("the registry holds %d server processes, at owner lock protocols %v, where the %s's should be its only one",
				len(protocols), protocols, name)
		}
		one := len(protocols) == 1
		if !one {
			select {
			case <-process.Exited:
				t.Fatalf("the %s exited before it registered:\n%s", name, process.Output.String())
			default:
			}
		}
		return readWith(protocols, process.Output), one
	})
	return registered.read[0]
}

// probedOwnerLockProtocols is the owner lock protocol each previous build registered when
// previousBuildOwnerLockProtocol booted it, by the build's lane (previousBuild.laneKey: its
// directory and, in an explicit supersede run, the fixture, its history and its builds). It lasts
// as long as the test binary, so the rows that ask boot one probe between them.
var probedOwnerLockProtocols = struct {
	sync.Mutex
	byLane map[string]int
}{byLane: map[string]int{}}

// previousBuildOwnerLockProtocol answers the owner lock protocol build registers, for a row that
// must know it before build boots on the row's own database. A probe there would be the very thing
// such a row tests: a build before the owner lock that boots on a database is an arrival there,
// which stamps the database's mark of an earlier build (owner_lock_legacy_mark) for an hour
// (store.OwnerLockMarkWindow) and puts every process of this tree on it in the mode beside an
// earlier build. So the probe boots build once alone, on a database of its own (laneDatabaseAfter, a
// clone the row's database is not, at this tree's schema, which build boots on: in production's
// order, or, for a supersede fixture's landed build, the fixture's preparation in its history, so
// the probe never boots L's release where N has not installed its schema) and a NATS server of its
// own, reads the protocol its process registers (registeredOwnerLockProtocol), and kills the
// process. The answer is kept by the build's lane for the rest of the test binary, and a later row
// reads it without a boot.
func previousBuildOwnerLockProtocol(t *testing.T, build previousBuild) int {
	t.Helper()
	probed := &probedOwnerLockProtocols
	probed.Lock()
	defer probed.Unlock()
	lane := build.laneKey()
	if protocol, known := probed.byLane[lane]; known {
		return protocol
	}
	name := "probe of the previous build (" + shortCommit(build.commit) + ")"
	database := laneDatabaseAfter(t, build)
	_, nats := multiprocessNATS(t)
	probe := build.executable().start(t, databaseURLOf(t, database),
		dispatchOptions{NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey})
	protocol := registeredOwnerLockProtocol(t, database, probe, name)
	waitTwoBuildHealthy(t, probe)
	if err := probe.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the %s: %v", name, err)
	}
	select {
	case <-probe.Exited:
	case <-time.After(30 * time.Second):
		t.Fatalf("the %s was still running 30s after it was killed:\n%s", name, probe.Output.String())
	}
	probed.byLane[lane] = protocol
	return protocol
}
