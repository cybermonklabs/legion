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
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const previousBuildVariable = "DISPATCH_PREVIOUS_BUILD"

const firstRolloutBuildVariable = "DISPATCH_FIRST_ROLLOUT_BUILD"

const firstRolloutRelease = "edb69e0d7588ec037847182e74a04a343a0664c9"

const rankFirstBuildVariable = "DISPATCH_RANK_FIRST_BUILD"

const rankFirstRelease = "4cf2bd80d2bb68ead8850588867fa1cc707a0461"

const releaseOneRelease = "139570488b6ac2583777eec74c682ee9706fa088"

type buildPart struct {
	path string
	dir  bool
}

// buildLayout is what one kind of earlier build's directory holds, as the script that builds it
// lays it out, and that script with its first arguments.
type buildLayout struct {
	builder string
	parts   []buildPart
}

// dispatchBuild is a Dispatch build, build-dispatch-build.sh's directory: every part of it a row
// reads. The previous, first-rollout, rank-first and release-one base builds are Dispatch builds.
var dispatchBuild = buildLayout{
	builder: "packages/envoy/scripts/build-dispatch-build.sh",
	parts: []buildPart{
		{"COMMIT", false},
		{"envoy-dispatch", false},
		{"dispatch.js", false},
		{"web/index.html", false},
		{"pmdoc/testdata/corpus", true},
		{"pmdoc/schema/blocks.json", false},
		{"text/testdata/dispatch-text-references.json", false},
		{"text/testdata/dispatch-href-references.json", false},
	},
}

type previousBuild struct {
	dir      string
	commit   string
	variable string
}

func openPreviousBuild(t *testing.T) previousBuild {
	t.Helper()
	return openBuild(t, previousBuildVariable, "--previous-release")
}

func openFirstRolloutBuild(t *testing.T) previousBuild {
	t.Helper()
	return openPinnedBuild(t, firstRolloutBuildVariable, firstRolloutRelease, dispatchBuild, "first-rollout", "firstRolloutRelease")
}

func openRankFirstBuild(t *testing.T) previousBuild {
	t.Helper()
	return openPinnedBuild(t, rankFirstBuildVariable, rankFirstRelease, dispatchBuild, "rank-first", "rankFirstRelease")
}

func openPinnedBuild(t *testing.T, variable, release string, layout buildLayout, what, pin string) previousBuild {
	t.Helper()
	buildArguments := "--commit " + release
	build := openBuildOf(t, variable, layout, buildArguments)
	if build.commit != release {
		t.Fatalf("%s=%s is a build of commit %s, but the %s build is commit %s (%s). Build it again with %s %s --out <dir>.",
			variable, build.dir, build.commit, what, release, pin, layout.builder, buildArguments)
	}
	return build
}

func openBuild(t *testing.T, variable, buildArguments string) previousBuild {
	t.Helper()
	return openBuildOf(t, variable, dispatchBuild, buildArguments)
}

// openBuildOf reads the build of layout the variable names. It skips the test when the variable is
// unset, naming the builder's arguments that build it, and fails it when the directory the
// variable names lacks any part of layout.
func openBuildOf(t *testing.T, variable string, layout buildLayout, buildArguments string) previousBuild {
	t.Helper()
	dir, set := os.LookupEnv(variable)
	if !set {
		t.Skipf("%s is unset. Build it with %s %s --out <dir>, then set %s=<dir>.",
			variable, layout.builder, buildArguments, variable)
	}
	if dir == "" {
		t.Fatalf("%s is set but empty. Set it to the directory %s wrote.", variable, layout.builder)
	}
	var missing []string
	for _, part := range layout.parts {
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
		t.Fatalf("%s=%s is not a complete build. It has no %s. Build it again with %s %s.",
			variable, dir, strings.Join(missing, ", "), layout.builder, buildArguments)
	}
	commit, err := os.ReadFile(filepath.Join(dir, "COMMIT"))
	if err != nil {
		t.Fatalf("read %s's COMMIT: %v", variable, err)
	}
	return previousBuild{dir: dir, commit: strings.TrimSpace(string(commit)), variable: variable}
}

func (b previousBuild) path(parts ...string) string {
	return filepath.Join(append([]string{b.dir}, parts...)...)
}

type twoBuilds struct {
	*dispatchPair
	build      previousBuild
	executable twoBuildExecutable
}

func laneDatabaseAfter(t *testing.T, build previousBuild, current twoBuildExecutable) *store.Store { //nolint:unused,nolintlint // used by the twobuild rows
	t.Helper()
	earlier := build.executable()
	key := "two builds after " + build.dir + ", migrated by " + current.path
	if build.variable != previousBuildVariable {
		return laneDatabase(t, key, earlier, current)
	}
	return laneDatabaseFromSolo(t, key, earlier, current)
}

func laneDatabase(t *testing.T, key string, earlier, later twoBuildExecutable) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, key, func(url string) error {
		migrateLaneDatabase(t, url, earlier, later)
		return nil
	})
}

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
			migrateInOrder(t, url, laneStep{binary, "boot"})
			return nil
		},
	}
}

func laneDatabaseFromSolo(t *testing.T, key string, earlier, later twoBuildExecutable) *store.Store {
	t.Helper()
	solo := soloMigrationTemplate(t, earlier)
	return storetest.OpenBuilt(t, storetest.Built{
		Key: key, From: &solo,
		Build: func(ctx context.Context, url string) error {
			if err := clearCopiedLaneSteps(ctx, url, earlier.stamp); err != nil {
				return err
			}
			migrateLaneDatabase(t, url, earlier, later)
			return nil
		},
	})
}

func clearCopiedLaneSteps(ctx context.Context, url, commit string) error { //nolint:unused,nolintlint // used by the twobuild rows, through laneDatabaseAfter and in the edited-migration row
	config, err := store.ConnConfig(url)
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	var steps []string
	if err := conn.QueryRow(ctx, `select coalesce(array_agg(seq || ' ' || build_commit || ' ' || step order by seq), '{}')
		from twobuild_harness.lane_steps`).Scan(&steps); err != nil {
		return fmt.Errorf("read the cold migration template's order witness: %w", err)
	}
	if want := "1 " + commit + " boot"; len(steps) != 1 || steps[0] != want {
		return fmt.Errorf("the cold migration template's order witness is %q; want %q alone", steps, want)
	}
	_, err = conn.Exec(ctx, `drop schema twobuild_harness cascade`)
	return err
}

const lanePageEntry = "/assets/index-twobuild-lane.js"

type laneStep struct { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
	binary twoBuildExecutable
	step   string
}

func migrateInOrder(t *testing.T, dsn string, steps ...laneStep) { //nolint:unused,nolintlint // used by the twobuild rows
	t.Helper()
	runLaneSteps(t, dsn, nil, nil, steps)
}

func migrateLaneDatabase(t *testing.T, dsn string, earlier, later twoBuildExecutable) { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
	t.Helper()
	runLaneSteps(t, dsn, seedThroughTheEarlierBuild, nil, []laneStep{{earlier, "boot"}, {later, "migrate"}})
}

func runLaneSteps(t *testing.T, dsn string, seed func(t *testing.T, p *dispatchProcess, dsn string), seedEnv map[string]string, steps []laneStep) { //nolint:unused,nolintlint // used by the twobuild, taskprogressroll and twobuild_release_one rows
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
			lane := testnats.Connect(t, nats)
			js, err := lane.JetStream()
			if err != nil {
				t.Fatalf("open JetStream on the lane step's NATS: %v", err)
			}
			declareClickHouseDurable(t, js)
			lane.Close()
			page := writeLanePage(t, "/assets/index-twobuild-earlier.js")
			options := dispatchOptions{NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey, WebDist: page}
			if seed != nil && i == 0 {
				options.Env = seedEnv
			}
			var p *dispatchProcess
			if step.binary.input == (twoBuildInput{}) {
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
			if seed != nil && i == 0 {
				seed(t, p, dsn)
			}
			stop(t, p)
			releaseProcessExit(t, p.Process, 0)
		}
		migrateSQL(t, db, `insert into twobuild_harness.lane_steps values ($1, $2, $3)`, i+1, commit, kind)
	}
}

// declareClickHouseDurable declares on js's server the durable a deployment's listener declares
// for ClickHouse (bus.EnsureClickHouseDurable). At its stop a process of any build waits up to
// githubrateevents.ShutdownGrace for that durable to read its GitHub rate lane, so without it each
// stop takes that grace.
func declareClickHouseDurable(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	durable := bus.ClickHouseDurableConfig()
	if _, err := js.AddConsumer(bus.Stream, &durable); err != nil {
		t.Fatalf("declare ClickHouse's durable: %v", err)
	}
}

func hasLaneMigrate(t *testing.T, binary string) bool { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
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

type laneMigrate struct { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
	*cmdtest.Process
	binary twoBuildExecutable
	file   *twoBuildFile
}

func startLaneMigrate(t *testing.T, binary twoBuildExecutable, dsn, webDist string, fixtureEnv ...string) *laneMigrate { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), binary.path, "migrate")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"HOME=" + cmd.Dir, "XDG_CONFIG_HOME=" + cmd.Dir, "XDG_DATA_HOME=" + cmd.Dir,
		"DATABASE_URL=" + dsn, "DISPATCH_WEB_DIST=" + webDist,
		"DISPATCH_AGENT_TOKEN=" + dispatchTestAgentToken, "DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1", "DISPATCH_NATS_DISABLED=1",
		"GOMAXPROCS=2",
	}
	cmd.Env = append(cmd.Env, fixtureEnv...)
	step := &laneMigrate{binary: binary}
	if binary.input != (twoBuildInput{}) {
		step.file = openTwoBuildCommand(t, binary, cmd)
	}
	step.Process = cmdtest.Start(t, "Dispatch migrate", cmd)
	return step
}

func finishLaneMigrate(t *testing.T, step *laneMigrate, want int) { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
	t.Helper()
	step.WaitExit(t, "its migrate step")
	if step.file != nil {
		recordTwoBuildCommand(t, step.binary, step.file, step.Cmd)
	}
	releaseProcessExit(t, step.Process, want)
}

func requireLaneMigrate(t *testing.T, db *store.Store, page string, p *laneMigrate) string { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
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

func lanePage(t *testing.T) string {
	t.Helper()
	return writeLanePage(t, lanePageEntry)
}

func writeLanePage(t *testing.T, entryPath string) string { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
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

func requireEarlierBuildFirst(t *testing.T, db *store.Store, earlierCommit string) { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
	t.Helper()
	if err := earlierBuildFirst(testwait.Context(t), db, earlierCommit); err != nil {
		t.Fatal(err)
	}
}

func requireEarlierBuildAlone(t *testing.T, db *store.Store, earlierCommit string) { //nolint:unused,nolintlint // used by the twobuild and twobuild_release_one rows
	t.Helper()
	var steps []string
	if err := db.Pool.QueryRow(testwait.Context(t), `select coalesce(array_agg(seq || ' ' || build_commit || ' ' || step order by seq), '{}')
		from twobuild_harness.lane_steps`).Scan(&steps); err != nil {
		t.Fatalf("read the two-build order witness: %v", err)
	}
	if want := []string{"1 " + earlierCommit + " boot"}; !slices.Equal(steps, want) {
		t.Fatalf("two-build order witness = %q; want %q alone, the earlier build's first boot", steps, want)
	}
}

func earlierBuildFirst(ctx context.Context, db *store.Store, earlierCommit string) error { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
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

func (b *twoBuilds) options(env map[string]string) dispatchOptions {
	return dispatchOptions{NATSURL: b.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env}
}

func (b *twoBuilds) startPrevious(t *testing.T, env map[string]string) *dispatchProcess {
	t.Helper()
	waitTwoBuildHealthy(t, b.launchPrevious(t, env))
	return b.a
}

func (b *twoBuilds) launchPrevious(t *testing.T, env map[string]string) *dispatchProcess {
	t.Helper()
	options := b.options(env)
	options.WebDist = b.build.path("web")
	b.a = b.build.executable().start(t, b.databaseURL(t), options)
	return b.a
}

func (b *twoBuilds) startCurrent(t *testing.T, env map[string]string) *dispatchProcess {
	t.Helper()
	b.b = b.launchCurrent(t, b.databaseURL(t), env)
	waitTwoBuildReady(t, b.b)
	return b.b
}

func (b *twoBuilds) launchCurrent(t *testing.T, dsn string, env map[string]string) *dispatchProcess { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
	t.Helper()
	values := map[string]string{}
	maps.Copy(values, env)
	values["DISPATCH_MIGRATE_STEP"] = "on"
	options := b.options(values)
	options.WebDist = lanePage(t)
	return b.executable.start(t, dsn, options)
}

func (b *twoBuilds) migrateLane(t *testing.T, binary twoBuildExecutable) { //nolint:unused,nolintlint // used by the twobuild and twobuild_release_one rows
	t.Helper()
	page := lanePage(t)
	requireLaneMigrate(t, b.database, page, startLaneMigrate(t, binary, b.databaseURL(t), page))
}

func waitTwoBuildReady(t *testing.T, process *dispatchProcess) { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
	t.Helper()
	waitReadyz(t, process)
	recordTwoBuildServer(t, process)
}

func (b *twoBuilds) previous() *dispatchProcess { return b.a }
func (b *twoBuilds) current() *dispatchProcess  { return b.b }

func (b *twoBuilds) buildName(p *dispatchProcess) string {
	if p == b.a {
		return b.previousName()
	}
	return b.currentName()
}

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

func getJSON(t *testing.T, p *dispatchProcess, path string, into any) []byte {
	t.Helper()
	answer, err := tryGetJSON(p.requestContext(), p, path, into)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func tryGetJSON(ctx context.Context, p *dispatchProcess, path string, into any) ([]byte, error) {
	answer, err := p.tryCallWithin(ctx, http.MethodGet, path, "", http.StatusOK)
	if err != nil {
		return nil, err
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			return nil, answerError{fmt.Errorf("decode GET %s: %w: %s", path, err, answer)}
		}
	}
	return answer, nil
}

func jsonBody(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode a request body: %v", err)
	}
	return string(body)
}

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
