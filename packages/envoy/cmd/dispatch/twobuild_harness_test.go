// Two builds of Dispatch serving one Postgres and one NATS at once, which is what a rolling release
// runs: the build that serves now (the previous build) and the build that rolls in beside it (this
// tree). Each row starts one envoy-dispatch of each build, on one database at this tree's schema
// that the builds migrated in production's order over rows the previous build wrote through its
// own API between its migrations and this tree's (laneDatabase, seedThroughTheEarlierBuild in
// twobuild_seed_test.go: the previous build boots on it, which is the SQL half of the rule in
// internal/dispatch/store/README.md), or on one the previous build alone migrated, where this
// tree's first process runs this tree's migrations (previousOnlyDatabase), and one NATS server,
// with one signing key, and drives the surface the other build's clients use: the CLI
// (twobuild_cli_test.go), the stored documents and the document
// socket (twobuild_documents_test.go), the messages and subscription settings on the bus
// (twobuild_messages_test.go), what the page admission does while the previous build's process
// is live and once it has left the registry (twobuild_transition_test.go), what the previous
// build does with a read-only personal token this tree mints (twobuild_read_token_test.go), the
// routes a personal token holding p0 keeps on each build (twobuild_p0_token_test.go), the block
// rows each build writes for a comment or a message whose body starts with U+FEFF
// (twobuild_item_blocks_test.go), every version each build stored read back through the other,
// the versions of a database the previous build alone migrated among them
// (twobuild_versions_test.go, on previousOnlyDatabase), and the board moves between equal
// neighbours beside a release that takes its project's rank lock first
// (twobuild_ranks_across_projects_test.go). This file is the harness every twobuild_*_test.go
// starts its builds with.
//
// The previous build is a directory packages/envoy/scripts/build-dispatch-build.sh writes, named by
// DISPATCH_PREVIOUS_BUILD. The suite skips only when that variable is unset; a directory it names
// that lacks a part fails the suite, naming the parts it lacks. The owner lock refusal rows
// use the protocol-0 build named by DISPATCH_FIRST_ROLLOUT_BUILD and held to firstRolloutRelease;
// the rows of twobuild_ranks_across_projects_test.go run the rank-first build named by
// DISPATCH_RANK_FIRST_BUILD on the same terms, held to rankFirstRelease. The
// content-versions migration row (twobuild_content_versions_test.go) has its fresh database
// migrated first by the build DISPATCH_RELEASE_BEFORE_BUILD names, held to the same parts, or by
// the previous build where that variable is unset. The current side is this tree: its server from cmdtest.BuildStamped, or from cmdtest.Build where the earlier build is
// this tree's commit (newTwoBuildsOf), its CLI bundled by build-dispatch-cli.sh, its corpus read
// from the working tree. Where a Bazel target declares them (twoBuildCurrentSource), the current
// side's servers, CLI and commit are the target's, and no row reads the checkout or git.
//
// The suite has its own build tag, twobuild, and its own targets
// (//packages/envoy/cmd/dispatch:dispatch_twobuild_*_test, packages/envoy/scripts/defs.bzl's
// dispatch_build_test), for the reason the multiprocess suite has its own: a row waits for durable
// hand-overs and settings polls, tens of seconds each. The cacheable targets hold their earlier
// builds as Bazel outputs: the pinned releases, each built from its commit
// (dispatch_release_build), or this tree's own (dispatch_tree_build). The other targets prepare
// theirs themselves (packages/envoy/scripts/dispatch-build-prepare.sh), from a verified cache
// entry of the commit where the leg restored one. This file carries no tag:
// the task progress rollout rows (twobuild_task_progress_test.go, under the tag taskprogressroll)
// start their two builds with the same harness, so every build of the package's tests compiles it,
// the untagged one with no caller, as block_index_lease_test.go is compiled for its two tags. A
// constraint naming both tags would keep it out of that build, but the CI planner's filter for a
// tag (TaggedFilter in tools/bazelci/configurations/tagged.go) takes a tag only in its bare form
// and refuses a file whose constraint names it any other way. It holds no test, so it adds none to
// any tag's filter.
// The pairs only this suite's rows start (newTwoBuilds and the constructors under it) are in
// twobuild_pairs_test.go, under the suite's tag, so the untagged build compiles none of them.
//
// Rows normally call t.Parallel first. They resolve every shared database template before
// reserving with dispatchSlots.reserve the maximum number of Dispatch processes they run at
// once, and reserve before the first such process starts. A row that runs only one process at
// a time needs no reservation. A row with a documented reason to run alone keeps that ordering.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ───── the previous build ───────────────────────────────────────────────────

// previousBuildVariable names the directory build-dispatch-build.sh wrote for the previous build.
const previousBuildVariable = "DISPATCH_PREVIOUS_BUILD"

// firstRolloutBuildVariable names the directory of the protocol-0 build the refusal rows run.
const firstRolloutBuildVariable = "DISPATCH_FIRST_ROLLOUT_BUILD"

// firstRolloutRelease is the protocol-0 build used by the publish, registration and migration
// refusal rows (twobuild_owner_lock_test.go). The tag legion-envoy-v30.20.2 is lightweight and can
// move, so the pin is the commit. FIRST_ROLLOUT_COMMIT in
// packages/envoy/scripts/dispatch-build-pins.txt holds the same commit.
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

// releaseBeforeBuildVariable names the directory build-dispatch-build.sh --previous-release wrote
// for the release this tree follows, where DISPATCH_PREVIOUS_BUILD is a build of main: the
// content-versions migration row boots it once on its fresh database, to migrate it, and stops it
// before this tree boots (openReleaseBeforeBuild). Unset, the previous build migrates that
// database first.
const releaseBeforeBuildVariable = "DISPATCH_RELEASE_BEFORE_BUILD"

// previousBuildParts is every part of a previous build's directory a row reads, as
// build-dispatch-build.sh lays it out.
var previousBuildParts = []struct {
	path string
	dir  bool
}{
	{"COMMIT", false},
	{"envoy-dispatch", false},
	{"dispatch.js", false},
	{"web/index.html", false},
	{"pmdoc/testdata/corpus", true},
	{"pmdoc/schema/blocks.json", false},
	{"text/testdata/dispatch-text-references.json", false},
	{"text/testdata/dispatch-href-references.json", false},
}

// previousBuild is the directory of the previous build and the commit it was built from.
type previousBuild struct {
	dir      string
	commit   string
	variable string
}

// openPreviousBuild reads DISPATCH_PREVIOUS_BUILD, openFirstRolloutBuild
// DISPATCH_FIRST_ROLLOUT_BUILD and openRankFirstBuild DISPATCH_RANK_FIRST_BUILD (openBuild).
func openPreviousBuild(t *testing.T) previousBuild {
	t.Helper()
	return openBuild(t, previousBuildVariable, "--previous-release")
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

// openReleaseBeforeBuild reads DISPATCH_RELEASE_BEFORE_BUILD (lookupBuild), and answers false when
// it is unset.
func openReleaseBeforeBuild(t *testing.T) (previousBuild, bool) {
	t.Helper()
	return lookupBuild(t, releaseBeforeBuildVariable, "--previous-release")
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

// openBuild reads the build the variable names (lookupBuild), and skips the test when the variable
// is unset, naming the build-dispatch-build.sh arguments that build it.
func openBuild(t *testing.T, variable, buildArguments string) previousBuild {
	t.Helper()
	build, set := lookupBuild(t, variable, buildArguments)
	if !set {
		t.Skipf("%s is unset. Build it with packages/envoy/scripts/build-dispatch-build.sh %s --out <dir>, then set %s=<dir>.",
			variable, buildArguments, variable)
	}
	return build
}

// lookupBuild reads the build the variable names, and answers false when the variable is unset.
// It fails the test when the variable is set but empty, or when the directory it names lacks any
// part a row reads, naming each part it lacks.
func lookupBuild(t *testing.T, variable, buildArguments string) (previousBuild, bool) {
	t.Helper()
	dir, set := os.LookupEnv(variable)
	if !set {
		return previousBuild{}, false
	}
	if dir == "" {
		t.Fatalf("%s is set but empty. Set it to the directory build-dispatch-build.sh wrote.", variable)
	}
	var missing []string
	for _, part := range previousBuildParts {
		info, err := os.Stat(filepath.Join(dir, part.path))
		switch {
		case err != nil:
			missing = append(missing, part.path)
		case part.dir && !info.IsDir(), !part.dir && info.IsDir():
			missing = append(missing, part.path+" (wrong kind of file)")
		case part.dir:
			if entries, err := os.ReadDir(filepath.Join(dir, part.path)); err != nil || len(entries) == 0 {
				missing = append(missing, part.path+" (empty)")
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
	return previousBuild{dir: dir, commit: strings.TrimSpace(string(commit)), variable: variable}, true
}

func (b previousBuild) path(parts ...string) string {
	return filepath.Join(append([]string{b.dir}, parts...)...)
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

// laneDatabaseAfter keeps this tree's migration-order control unstamped: the lane page must
// distinguish an earlier-first boot even when the earlier build is this checkout's own build.
func laneDatabaseAfter(t *testing.T, build previousBuild) *store.Store {
	t.Helper()
	earlier := build.executable()
	later := unstampedTwoBuildExecutable(t, "migration-order")
	key := "two builds after " + build.dir
	if build.variable != previousBuildVariable {
		// The other pinned releases have no solo reference comparison.
		return laneDatabase(t, key, earlier, later)
	}
	return laneDatabaseFromSolo(t, key, earlier, later)
}

// laneDatabase is the database a row's two builds share: a clone of a template made once per key
// in the test binary, in production's order, over rows the earlier build wrote. The earlier build
// migrates the empty database, as the release before this tree migrated production's, and writes
// rows through its own API (seedThroughTheEarlierBuild); the later one then migrates it forward
// over those rows, as a rollout does (migrateLaneDatabase), so the earlier build boots on
// what production would hold, and every row of the suite runs over the seeded rows. A database the
// later build migrated from empty, as storetest.Open's is for this tree, records the later
// build's text of every migration as applied, which an earlier build that judges the applied text
// refuses wherever the later one edits a migration it holds: the lane would be red for every pull
// request that edits a shipped migration, its replaces line in place
// (TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration, which
// migrates its own database in the same order).
func laneDatabase(t *testing.T, key string, earlier, later twoBuildExecutable) *store.Store {
	t.Helper()
	return migratedDatabase(t, key, func(url string) { migrateLaneDatabase(t, url, earlier, later) })
}

// migratedDatabase is a clone of a template made once per key in the test binary, which migrate
// brings to its schema by booting builds on its empty database.
func migratedDatabase(t *testing.T, key string, migrate func(url string)) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, key, func(url string) error {
		migrate(url)
		return nil
	})
}

// soloMigrationTemplate keys the cold migration by the bytes the server will execute.
// Build stamps and recorded migration identities can agree for different executables.
func soloMigrationTemplate(t *testing.T, binary twoBuildExecutable) storetest.Built {
	t.Helper()
	file, err := twoBuildDigests.open(binary.path)
	if err != nil {
		t.Fatalf("measure solo migration executable: %v", err)
	}
	key := "solo " + file.sha256
	t.Logf("solo template for %s is keyed %s", binary.path, key)
	return storetest.Built{
		Key: key, From: storetest.Template1,
		Build: func(_ context.Context, url string) error {
			file.requirePath(t, binary.path)
			migrateInOrder(t, url, binary)
			return nil
		},
	}
}

// laneDatabaseFromSolo seeds a copy of the earlier executable's cold template before
// the later build migrates it. No seeded writes reach the solo template.
func laneDatabaseFromSolo(t *testing.T, key string, earlier, later twoBuildExecutable) *store.Store {
	t.Helper()
	solo := soloMigrationTemplate(t, earlier)
	return storetest.OpenBuilt(t, storetest.Built{
		Key: key, From: &solo,
		Build: func(ctx context.Context, url string) error {
			if err := clearCopiedLanePublisher(ctx, url, earlier.stamp); err != nil {
				return err
			}
			migrateLaneDatabase(t, url, earlier, later)
			return nil
		},
	})
}

// clearCopiedLanePublisher checks and removes the source's first-publisher receipt from the
// copy. Otherwise a later-first boot could keep the inherited receipt and pass the order check.
// The cold boot serves one dashboard distribution, so the build-keyed table has at most one match.
func clearCopiedLanePublisher(ctx context.Context, url, commit string) error {
	config, err := store.ConnConfig(url)
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	tag, err := conn.Exec(ctx, "delete from dashboard_builds where entry = $1 and commit = $2", lanePageEntry, commit)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("the cold migration template has %d first publishers for %s at %q, want one", tag.RowsAffected(), lanePageEntry, commit)
	}
	return nil
}

// lanePageEntry is the entry chunk of lanePage, the dashboard every process laneBoots starts
// serves.
const lanePageEntry = "/assets/index-twobuild-lane.js"

// migrateInOrder boots each of binaries in turn alone on the database url names (laneBoots), and
// stops it as a deploy does once it serves: the first migrates the empty database, as a release
// before this one migrated production's, and each after it migrates the database forward, as each
// rollout does. It writes no row of its own, so the database holds only what the binaries' boots
// write; the lane's database is migrateLaneDatabase's, which carries the earlier build's seeded
// rows.
func migrateInOrder(t *testing.T, url string, binaries ...twoBuildExecutable) {
	t.Helper()
	boot := laneBoots(t, url)
	for _, binary := range binaries {
		stop(t, boot(binary))
	}
}

// migrateLaneDatabase boots earlier, seeds through its API, and boots later over those rows.
func migrateLaneDatabase(t *testing.T, url string, earlier, later twoBuildExecutable) {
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

// requireEarlierBuildFirst fails the test unless b's earlier build booted first on b's database,
// before this tree did, which is production's order. The database's row of lanePage keeps the
// commit of the first process that published it (laneBoots), and of the two only the earlier
// build's binary carries a commit (build-dispatch-build.sh stamps it; cmdtest.Build stamps none).
// A database the earlier build never booted on, as storetest.Open's, holds no such row, and one
// this tree booted first names the empty commit.
func requireEarlierBuildFirst(t *testing.T, b *twoBuilds) {
	t.Helper()
	var commits []string
	if err := b.database.Pool.QueryRow(context.Background(),
		"select coalesce(array_agg(commit order by commit), '{}') from dashboard_builds where entry = $1", lanePageEntry).Scan(&commits); err != nil {
		t.Fatalf("read which build published the lane's page first: %v", err)
	}
	if len(commits) != 1 || commits[0] != b.build.commit {
		t.Fatalf("the database the rows run on was not migrated first by the %s: its rows of the lane's page (%s in dashboard_builds) name the commits %q; want exactly %s, the build that boots first in production's order",
			b.previousName(), lanePageEntry, commits, b.build.commit)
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
