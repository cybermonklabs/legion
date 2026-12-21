// Two builds of Dispatch serving one Postgres and one NATS at once, which is what a rolling release
// runs: the build that serves now (the previous build) and the build that rolls in beside it (this
// tree). The earlier build boots first and writes rows through its own API
// (seedThroughTheEarlierBuild in twobuild_seed_test.go), then the candidate runs migrate over those
// rows on the same database (laneDatabase), which is the SQL half of the rule in
// internal/dispatch/store/README.md. The upgrade and rollback rows also serve from the
// earlier build during the step. Each pair shares a NATS server and signing key and drives the
// other build's clients: the CLI (twobuild_cli_test.go), the stored documents and the document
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
//
// Rows normally call t.Parallel first. They resolve every shared database template before
// reserving with dispatchSlots.reserve the maximum number of Dispatch processes they run at
// once, and reserve before the first such process starts. A row that runs only one process at
// a time needs no reservation. A row with a documented reason to run alone keeps that ordering.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	return previousBuild{dir: dir, commit: strings.TrimSpace(string(commit)), variable: variable}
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
	// executable is this tree's server: the stamped ordinary build, or, where build is the commit
	// of this tree's current side (twoBuildCurrentSource), the unstamped same-source control
	// (newTwoBuildsOf). Its migrate step prepares the lane's database (laneDatabaseAfter).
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
// test unless build booted on it first (requireEarlierBuildFirst). This tree's server carries the
// commit of this tree's current side (twoBuildCurrentSource: the checkout's, or the one the Bazel
// target declares) unless build is that commit, as in dispatch_twobuild_same_test: stamped, both
// servers would register one commit, each would count the other as its own build (docs'
// tick.AnotherBuild compares those commits), and the pair would run none of the paths only a roll
// reaches. There it is the unstamped same-source control, whose empty commit keeps the two servers
// two builds; its binary keeps its current-build receipt, and its records name the control.
func newTwoBuildsOf(t *testing.T, build previousBuild) *twoBuilds {
	t.Helper()
	current := currentExecutableBeside(t, build)
	b := &twoBuilds{dispatchPair: newPairOn(t, laneDatabaseAfter(t, build, current)), build: build,
		executable: current}
	requireEarlierBuildFirst(t, b.database, build.commit)
	return b
}

// currentExecutableBeside is this tree's server beside build, as newTwoBuildsOf says: the stamped
// ordinary build, or the unstamped same-source control where build is this tree's commit
// (twoBuildCurrentSource).
func currentExecutableBeside(t *testing.T, build previousBuild) twoBuildExecutable { //nolint:unused // used by the twobuild rows
	t.Helper()
	if _, commit := twoBuildCurrentSource(t); build.commit != commit {
		return currentTwoBuildExecutable(t)
	}
	current := unstampedTwoBuildExecutable(t, "same-source-pair")
	keepTwoBuildCurrentBuild(t, "envoy-dispatch", current.path, twoBuildServerBuilder("cmdtest.Build"), current.input.Directory, current.input.CheckoutCommit)
	return current
}

// laneDatabaseAfter is the lane's database for build, the earlier side, and current, this tree's
// server, whose migrate step prepares it: the step records current's release build, which a
// step-on process of current needs before it is ready (readiness.Check). The template's key names
// current, so a template made by another candidate is never cloned for it.
func laneDatabaseAfter(t *testing.T, build previousBuild, current twoBuildExecutable) *store.Store { //nolint:unused // used by the twobuild rows
	t.Helper()
	return laneDatabase(t, "two builds after "+build.dir+", migrated by "+current.path, build.executable(), current)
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
// (owner_lock_legacy_mark) is cleared after the release step, as every test database starts without one.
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

// lanePageEntry is the entry chunk of the dashboard used by the candidate step and serving boot.
const lanePageEntry = "/assets/index-twobuild-lane.js"

type laneStep struct { //nolint:unused // used by the twobuild and taskprogressroll rows
	binary twoBuildExecutable
	step   string
}

// migrateInOrder records each completed step in a schema owned by the harness, not the app. The
// preceding build boots even when it knows migrate: this is also the order when CI pairs the
// candidate with itself. An unsupported binary may boot, but cannot leave a migrate witness. It
// writes no row in the app's tables, so those hold only what the steps write; the lane's database
// is migrateInOrderOverSeededRows', which carries the earlier build's seeded rows.
func migrateInOrder(t *testing.T, dsn string, steps ...laneStep) { //nolint:unused // used by the twobuild rows
	t.Helper()
	runLaneSteps(t, dsn, false, steps)
}

// migrateInOrderOverSeededRows is migrateInOrder of earlier's boot and then later's migrate step,
// with the earlier build writing rows through its own API before it stops
// (seedThroughTheEarlierBuild): the later build's migrations then run over those rows, as a
// rollout's run over what production holds.
func migrateInOrderOverSeededRows(t *testing.T, dsn string, earlier, later twoBuildExecutable) { //nolint:unused // used by the twobuild and taskprogressroll rows
	t.Helper()
	runLaneSteps(t, dsn, true, []laneStep{{earlier, "boot"}, {later, "migrate"}})
}

// runLaneSteps runs steps in order on the database dsn names and records each one it completes
// (migrateInOrder). With seed, the first step's boot writes rows through its own API before it
// stops (seedThroughTheEarlierBuild).
func runLaneSteps(t *testing.T, dsn string, seed bool, steps []laneStep) { //nolint:unused // used by the twobuild and taskprogressroll rows
	t.Helper()
	db, err := store.Open(testwait.Context(t), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Pool.Close()
	migrateSQL(t, db, `create schema twobuild_harness;
		create table twobuild_harness.lane_steps (
			seq int primary key, build_commit text not null, step text not null
		)`)
	for i, step := range steps {
		var commit string
		kind := step.step
		if supported := hasLaneMigrate(t, step.binary.path); supported && kind == "migrate" {
			page := lanePage(t)
			p := startLaneMigrate(t, step.binary, dsn, page)
			commit = requireLaneMigrate(t, db, page, p)
		} else {
			kind = "boot"
			_, nats := multiprocessNATS(t)
			// The earlier boot must not publish the candidate's build and mask a missing step.
			page := writeLanePage(t, "/assets/index-twobuild-earlier.js")
			options := dispatchOptions{NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey, WebDist: page}
			var p *dispatchProcess
			if step.binary.input == (twoBuildInput{}) {
				// A harness self-test's stand-in names no build input and boots unrecorded. The shim
				// of TestTheHarnessSendsMigrateOnlyToABuildThatHasIt execs another file, which a
				// measured start refuses, and the stand-in of
				// TestTheLaneRecordsThePreviousBuildThenTheCandidatesStep carries no stamp, so a
				// measured start would refuse the commit it reports.
				options.Binary = step.binary.path
				p = startDispatchProcessWith(t, dsn, options)
				p.waitHealthy(t)
			} else {
				p = step.binary.start(t, dsn, options)
				waitTwoBuildHealthy(t, p)
			}
			var health struct{ Commit string }
			getJSON(t, p, "/healthz", &health)
			commit = health.Commit
			if seed && i == 0 {
				seedThroughTheEarlierBuild(t, p, dsn)
			}
			stop(t, p)
			releaseProcessExit(t, p.Process, 0)
		}
		migrateSQL(t, db, `insert into twobuild_harness.lane_steps values ($1, $2, $3)`, i+1, commit, kind)
	}
}

// hasLaneMigrate probes help without inheriting any settings or a database URL.
func hasLaneMigrate(t *testing.T, binary string) bool { //nolint:unused // used by the twobuild and taskprogressroll rows
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), binary, "migrate", "--help")
	cmd.Env = []string{}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true
	case errors.As(err, &exit) && exit.ExitCode() == 2:
		return false
	default:
		t.Fatalf("probe %s migrate --help: %v:\n%s", binary, err, out)
		return false
	}
}

// laneMigrate is a migrate step started over a lane's database. It runs asynchronously, because
// some rows hold a lock while migrate runs, and finishLaneMigrate measures it once it has exited.
type laneMigrate struct { //nolint:unused // used by the twobuild and taskprogressroll rows
	*cmdtest.Process
	binary twoBuildExecutable
	// file is binary measured before exec; nil for a harness self-test's stand-in, which names no
	// build input and runs unrecorded, as its boot does in migrateInOrder.
	file *twoBuildFile
}

func startLaneMigrate(t *testing.T, binary twoBuildExecutable, dsn, webDist string) *laneMigrate { //nolint:unused // used by the twobuild and taskprogressroll rows
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), binary.path, "migrate")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"HOME=" + cmd.Dir, "XDG_CONFIG_HOME=" + cmd.Dir, "XDG_DATA_HOME=" + cmd.Dir,
		"DATABASE_URL=" + dsn, "DISPATCH_WEB_DIST=" + webDist,
		"DISPATCH_AGENT_TOKEN=" + dispatchTestAgentToken, "DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1", "DISPATCH_NATS_DISABLED=1",
	}
	step := &laneMigrate{binary: binary}
	if binary.input != (twoBuildInput{}) {
		step.file = openTwoBuildCommand(t, binary, cmd)
	}
	step.Process = cmdtest.Start(t, "Dispatch migrate", cmd)
	return step
}

// finishLaneMigrate records step once it has exited, as runTwoBuildCommand records a subcommand
// whatever its exit (the executable still at its path, and a command consumption with its exit
// code), and then requires it to have exited with want.
func finishLaneMigrate(t *testing.T, step *laneMigrate, want int) { //nolint:unused // used by the twobuild and taskprogressroll rows
	t.Helper()
	step.WaitExit(t, "its migrate step")
	if step.file != nil {
		recordTwoBuildCommand(t, step.binary, step.file, step.Cmd)
	}
	releaseProcessExit(t, step.Process, want)
}

// requireLaneMigrate checks that migrate exited successfully and the lane holds its dashboard
// build and asset links. The completion line identifies the stamped commit or executable hash.
func requireLaneMigrate(t *testing.T, db *store.Store, page string, p *laneMigrate) string { //nolint:unused // used by the twobuild and taskprogressroll rows
	t.Helper()
	finishLaneMigrate(t, p, 0)
	const completed = "migrate: completed release build "
	var commit string
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		if build, ok := strings.CutPrefix(line, completed); ok {
			commit = build
		}
	}
	if commit == "" {
		t.Fatalf("migrate did not identify its release:\n%s", p.Output)
	}
	build, _, err := dashboard.BuildID(page)
	if err != nil {
		t.Fatal(err)
	}
	assets, err := dashboard.ListAssets(page)
	if err != nil {
		t.Fatal(err)
	}
	published, err := readiness.CheckAssets(testwait.Context(t), db.Pool, build, assets)
	if err != nil {
		t.Fatal(err)
	}
	if !published {
		t.Fatalf("migrate did not publish dashboard build %s with assets %v:\n%s", build, assets, p.Output)
	}
	return commit
}

// lanePage writes the same bytes in every test, so the candidate starts with the dashboard build
// that its migrate step published, even when the database was cloned from a lane template.
func lanePage(t *testing.T) string {
	t.Helper()
	return writeLanePage(t, lanePageEntry)
}

func writeLanePage(t *testing.T, entryPath string) string { //nolint:unused // used by the twobuild and taskprogressroll rows
	t.Helper()
	dir := t.TempDir()
	entry := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(entryPath, "/")))
	if err := os.MkdirAll(filepath.Dir(entry), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry, []byte("// the two-build lane's page\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	page := `<!doctype html><script type="module" src="` + entryPath + `"></script>` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// requireEarlierBuildFirst fails the test unless the lane recorded an earlier boot and a candidate
// migrate, in that order. The verdict is also used by the order test's negative controls.
func requireEarlierBuildFirst(t *testing.T, db *store.Store, earlierCommit string) { //nolint:unused // used by the twobuild and taskprogressroll rows
	t.Helper()
	if err := earlierBuildFirst(testwait.Context(t), db, earlierCommit); err != nil {
		t.Fatal(err)
	}
}

func earlierBuildFirst(ctx context.Context, db *store.Store, earlierCommit string) error { //nolint:unused // used by the twobuild and taskprogressroll rows
	type record struct {
		Seq         int
		BuildCommit string
		Step        string
	}
	rows, err := db.Pool.Query(ctx, `select seq, build_commit, step from twobuild_harness.lane_steps order by seq`)
	if err != nil {
		return fmt.Errorf("read the two-build order witness: %w", err)
	}
	steps, err := pgx.CollectRows(rows, pgx.RowToStructByPos[record])
	if err != nil {
		return fmt.Errorf("read the two-build order witness: %w", err)
	}
	if len(steps) != 2 || steps[0] != (record{1, earlierCommit, "boot"}) ||
		steps[1].Seq != 2 || steps[1].Step != "migrate" || steps[1].BuildCommit == "" {
		return fmt.Errorf("two-build order witness = %+v; want successful boot of %q, then successful candidate migrate", steps, earlierCommit)
	}
	return nil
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

// startCurrent starts the candidate over a database its migrate command prepared.
func (b *twoBuilds) startCurrent(t *testing.T, env map[string]string) *dispatchProcess {
	t.Helper()
	b.b = b.launchCurrent(t, b.databaseURL(t), env)
	waitTwoBuildReady(t, b.b)
	return b.b
}

func (b *twoBuilds) launchCurrent(t *testing.T, dsn string, env map[string]string) *dispatchProcess { //nolint:unused // used by the twobuild and taskprogressroll rows
	t.Helper()
	values := map[string]string{}
	maps.Copy(values, env)
	values["DISPATCH_MIGRATE_STEP"] = "on"
	options := b.options(values)
	options.WebDist = lanePage(t)
	return b.executable.start(t, dsn, options)
}

// waitTwoBuildReady waits for a step-on process's readiness (waitReadyz) and then records the
// server it runs, as waitTwoBuildHealthy does for a process that serves once it is healthy.
func waitTwoBuildReady(t *testing.T, process *dispatchProcess) { //nolint:unused // used by the twobuild and taskprogressroll rows
	t.Helper()
	waitReadyz(t, process)
	recordTwoBuildServer(t, process)
}

// migrateLane runs binary's migrate step over the pair's database with a lane page and requires it
// to exit 0 and publish that page.
func (b *twoBuilds) migrateLane(t *testing.T, binary twoBuildExecutable) { //nolint:unused // used by the twobuild rows
	t.Helper()
	page := lanePage(t)
	requireLaneMigrate(t, b.database, page, startLaneMigrate(t, binary, b.databaseURL(t), page))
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
// previousBuildOwnerLockProtocol booted it, by the build's directory. It lasts as long as the test
// binary, so the rows that ask boot one probe between them.
var probedOwnerLockProtocols = struct {
	sync.Mutex
	byDir map[string]int
}{byDir: map[string]int{}}

// previousBuildOwnerLockProtocol answers the owner lock protocol build registers, for a row that
// must know it before build boots on the row's own database. A probe there would be the very thing
// such a row tests: a build before the owner lock that boots on a database is an arrival there,
// which stamps the database's mark of an earlier build (owner_lock_legacy_mark) for an hour
// (store.OwnerLockMarkWindow) and puts every process of this tree on it in the mode beside an
// earlier build. So the probe boots build once alone, on a database of its own (laneDatabaseAfter, a
// clone the row's database is not, at this tree's schema in production's order, which build boots
// on) and a NATS server of its own, reads the protocol its process registers
// (registeredOwnerLockProtocol), and kills the process. The answer is kept by the build's directory
// for the rest of the test binary, and a later row reads it without a boot.
func previousBuildOwnerLockProtocol(t *testing.T, build previousBuild) int {
	t.Helper()
	probed := &probedOwnerLockProtocols
	probed.Lock()
	defer probed.Unlock()
	if protocol, known := probed.byDir[build.dir]; known {
		return protocol
	}
	name := "probe of the previous build (" + shortCommit(build.commit) + ")"
	database := laneDatabaseAfter(t, build, currentExecutableBeside(t, build))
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
	probed.byDir[build.dir] = protocol
	return protocol
}
