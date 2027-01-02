package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	previousBuildVariable  = "DISPATCH_PREVIOUS_BUILD"
	candidateBuildVariable = "DISPATCH_CANDIDATE_BUILD"
	pairFixturesVariable   = "DISPATCH_PAIR_FIXTURES"
)

const releaseOneRelease = "42f3fd732fbc027913c1fac3ba204dd153ce5044"

type buildPart struct {
	path string
	dir  bool
}

var previousBuildParts = []buildPart{
	{"COMMIT", false},
	{"envoy-dispatch", false},
	{"dispatch.js", false},
	{"web/index.html", false},
	{"pmdoc/testdata/corpus", true},
	{"pmdoc/schema/blocks.json", false},
	{"text/testdata/dispatch-text-references.json", false},
	{"text/testdata/dispatch-href-references.json", false},
}

var publishedImageParts = []buildPart{
	{"envoy-dispatch", false},
	{"web/index.html", false},
}

var pairFixtureParts = []buildPart{
	{"pmdoc/testdata/corpus", true},
	{"pmdoc/schema/blocks.json", false},
	{"text/testdata/dispatch-text-references.json", false},
	{"text/testdata/dispatch-href-references.json", false},
}

type previousBuild struct {
	dir      string
	commit   string
	variable string
	earlier  bool
	image    *publishedImage
}

type publishedImage struct {
	role, index, manifest, platform, executable, fixtures string
}

func openPreviousBuild(t *testing.T) previousBuild {
	t.Helper()
	return openBuild(t, previousBuildVariable, "--previous-release")
}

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

func openBuild(t *testing.T, variable, buildArguments string) previousBuild {
	t.Helper()
	dir, set := os.LookupEnv(variable)
	if !set {
		if variable == previousBuildVariable && publishedPair() {
			t.Fatalf("%s is set and %s is not. The runner gives both builds of a pair as published images, so a previous build from source does not stand in.",
				candidateBuildVariable, variable)
		}
		t.Skipf("%s is unset. Build it with packages/envoy/scripts/build-dispatch-build.sh %s --out <dir>, then set %s=<dir>.",
			variable, buildArguments, variable)
	}
	if dir == "" {
		t.Fatalf("%s is set but empty. Set it to the directory build-dispatch-build.sh wrote.", variable)
	}
	if _, err := os.Stat(filepath.Join(dir, "INDEX_DIGEST")); err == nil || publishedPair() {
		return openPublishedBuild(t, variable, "previous")
	}
	if missing := missingParts(dir, previousBuildParts); len(missing) > 0 {
		t.Fatalf("%s=%s is not a complete build. It has no %s. Build it again with packages/envoy/scripts/build-dispatch-build.sh %s.",
			variable, dir, strings.Join(missing, ", "), buildArguments)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "COMMIT"))
	if err != nil {
		t.Fatalf("read the previous build's COMMIT: %v", err)
	}
	commit := strings.TrimSpace(string(raw))
	return previousBuild{dir: dir, commit: commit, variable: variable, earlier: !isCurrentCommit(t, commit)}
}

func missingParts(root string, parts []buildPart) []string {
	var missing []string
	for _, part := range parts {
		info, err := os.Stat(filepath.Join(root, part.path))
		switch {
		case err != nil:
			missing = append(missing, part.path)
		case part.dir && !info.IsDir(), !part.dir && info.IsDir():
			missing = append(missing, part.path+" (wrong kind of file)")
		case part.dir:
			if entries, err := os.ReadDir(filepath.Join(root, part.path)); err != nil || len(entries) == 0 {
				missing = append(missing, part.path+" (empty)")
			}
		}
	}
	return missing
}

func publishedPair() bool {
	_, set := os.LookupEnv(candidateBuildVariable)
	return set
}

func publishedCandidate(t *testing.T) (previousBuild, bool) {
	t.Helper()
	if !publishedPair() {
		return previousBuild{}, false
	}
	return openPublishedBuild(t, candidateBuildVariable, "candidate"), true
}

var (
	imageDigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	fileDigestPattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func openPublishedBuild(t *testing.T, variable, role string) previousBuild {
	t.Helper()
	dir, err := filepath.Abs(os.Getenv(variable))
	if err != nil || os.Getenv(variable) == "" {
		t.Fatalf("%s=%q names no directory: %v", variable, os.Getenv(variable), err)
	}
	read := func(name string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s=%s holds no %s, so it is no published image that packages/envoy/scripts/release-pairs-bundle.sh prepare wrote. A build from source does not stand in for the %s build: %v",
				variable, dir, name, role, err)
		}
		return strings.TrimSpace(string(raw))
	}
	image := &publishedImage{index: read("INDEX_DIGEST")}
	image.role, image.manifest, image.platform, image.executable = read("ROLE"), read("MANIFEST_DIGEST"), read("PLATFORM"), read("EXECUTABLE_SHA256")
	commit := read("COMMIT")
	if image.role != role {
		t.Fatalf("%s=%s holds the %s image, and this test takes it as the %s build", variable, dir, image.role, role)
	}
	if !imageDigestPattern.MatchString(image.index) || !imageDigestPattern.MatchString(image.manifest) ||
		!fileDigestPattern.MatchString(image.executable) || !currentCommitPattern.MatchString(commit) {
		t.Fatalf("%s=%s holds a digest or a commit of the wrong form: INDEX_DIGEST %q, MANIFEST_DIGEST %q, EXECUTABLE_SHA256 %q, COMMIT %q",
			variable, dir, image.index, image.manifest, image.executable, commit)
	}
	if missing := missingParts(dir, publishedImageParts); len(missing) > 0 {
		t.Fatalf("%s=%s is not a complete published image. It has no %s. Prepare it again with packages/envoy/scripts/release-pairs-bundle.sh prepare.",
			variable, dir, strings.Join(missing, ", "))
	}
	fixtures := os.Getenv(pairFixturesVariable)
	if fixtures == "" {
		t.Fatalf("%s is unset or empty. A released image holds no test fixtures, so the runner gives those of each build's commit in %s/<commit>.",
			pairFixturesVariable, pairFixturesVariable)
	}
	image.fixtures = filepath.Join(fixtures, commit)
	if missing := missingParts(image.fixtures, pairFixtureParts); len(missing) > 0 {
		t.Fatalf("%s holds no %s of commit %s, the %s build. Write them with packages/envoy/scripts/release-pairs-bundle.sh fixtures.",
			image.fixtures, strings.Join(missing, ", "), commit, role)
	}
	t.Logf("%s holds the build of commit %s", variable, commit)
	t.Logf("%s is the published %s image %s, platform manifest %s (%s), with the fixtures of commit %s from %s",
		variable, role, image.index, image.manifest, image.platform, commit, image.fixtures)
	build := previousBuild{dir: dir, commit: commit, variable: variable, image: image}
	if role == "previous" {
		build.earlier = !isCurrentCommit(t, commit)
	}
	return build
}

func (b previousBuild) path(parts ...string) string {
	if b.image != nil && len(parts) > 0 && (parts[0] == "pmdoc" || parts[0] == "text") {
		return filepath.Join(append([]string{b.image.fixtures}, parts...)...)
	}
	return filepath.Join(append([]string{b.dir}, parts...)...)
}

type twoBuilds struct {
	*dispatchPair
	build      previousBuild
	executable twoBuildExecutable
	heartbeat  time.Duration
}

func laneDatabaseAfter(t *testing.T, build previousBuild, current twoBuildExecutable) *store.Store { //nolint:unused,nolintlint // used by the twobuild rows
	t.Helper()
	earlier := build.executable()
	key := "two builds after " + build.dir + ", migrated by " + current.path
	return laneDatabaseFromSolo(t, key, earlier, current)
}

type builtByProcesses struct {
	built storetest.Built
}

func (b builtByProcesses) open(t *testing.T) *store.Store {
	t.Helper()
	if holding := dispatchSlots.holding(t.Name()); holding > 0 {
		t.Fatalf("%s opens a database that Dispatch processes build while it, or a test above it, holds %d process "+
			"slots. The test that builds it waits for a slot, so tests that hold every slot and wait for the database "+
			"never end: open it before dispatchSlots.reserve, and open such databases one after the other, because "+
			"the processes that build one hold slots too", t.Name(), holding)
	}
	return storetest.OpenBuilt(t, b.built)
}

func soloMigrationTemplate(t *testing.T, binary twoBuildExecutable) builtByProcesses {
	t.Helper()
	file, err := twoBuildDigests.open(binary.path)
	if err != nil {
		t.Fatalf("measure solo migration executable: %v", err)
	}
	key := "solo " + file.sha256
	t.Logf("solo template for %s is keyed %s", binary.path, key)
	return builtByProcesses{storetest.Built{
		Key: key, From: storetest.Template1,
		Build: func(_ context.Context, url string) error {
			file.requirePath(t, binary.path)
			migrateInOrder(t, url, laneStep{binary, "boot"})
			return nil
		},
	}}
}

func laneDatabaseFromSolo(t *testing.T, key string, earlier, later twoBuildExecutable) *store.Store {
	t.Helper()
	solo := soloMigrationTemplate(t, earlier)
	return builtByProcesses{storetest.Built{
		Key: key, From: &solo.built,
		Build: func(ctx context.Context, url string) error {
			if err := clearCopiedLaneSteps(ctx, url, earlier.stamp); err != nil {
				return err
			}
			migrateLaneDatabase(t, url, earlier, later)
			return nil
		},
	}}.open(t)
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

type laneStep struct { //nolint:unused,nolintlint // used by the twobuild rows
	binary twoBuildExecutable
	step   string
}

func migrateInOrder(t *testing.T, dsn string, steps ...laneStep) { //nolint:unused,nolintlint // used by the twobuild rows
	t.Helper()
	runLaneSteps(t, dsn, nil, nil, steps)
}

func migrateLaneDatabase(t *testing.T, dsn string, earlier, later twoBuildExecutable) { //nolint:unused,nolintlint // used by the twobuild rows
	t.Helper()
	runLaneSteps(t, dsn, func(t *testing.T, p *dispatchProcess, dsn string) {
		seedThroughTheEarlierBuild(t, p, dsn)
	}, nil, []laneStep{{earlier, "boot"}, {later, "migrate"}})
}

func runLaneSteps(t *testing.T, dsn string, seed func(t *testing.T, p *dispatchProcess, dsn string), seedEnv map[string]string, steps []laneStep) { //nolint:unused,nolintlint // used by the twobuild and twobuild_release_one rows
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
		if step.step == "migrate" {
			page := lanePage(t)
			p := startLaneMigrate(t, step.binary, dsn, page, nil)
			commit = requireLaneMigrate(t, db, page, p)
		} else {
			_, nats := multiprocessNATS(t)
			declareClickHouseDurable(t, nats)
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
			for _, hold := range endLiveHolds(t, db) {
				if step.binary.earlier {
					t.Logf("the stopped earlier build %s left a live hold, which ends here: %s", commit, hold)
				} else {
					t.Errorf("the stopped build %s left a live hold: %s; want none, so that the next server can take it at once", commit, hold)
				}
			}
		}
		migrateSQL(t, db, `insert into twobuild_harness.lane_steps values ($1, $2, $3)`, i+1, commit, step.step)
	}
}

func endLiveHolds(t *testing.T, db *store.Store) []string { //nolint:unused,nolintlint // used by the twobuild rows
	t.Helper()
	rows, err := db.Pool.Query(testwait.Context(t), `
		update duty_holds held set expires_at = now()
		from (select name, expires_at - now() as remaining from duty_holds where expires_at > now()) live
		where held.name = live.name
		returning live.name || ', with ' || live.remaining || ' left'`)
	if err != nil {
		t.Fatalf("end the live holds: %v", err)
	}
	ended, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the live holds that ended: %v", err)
	}
	return ended
}

func declareClickHouseDurable(t *testing.T, natsURL string) { //nolint:unused,nolintlint // used by the twobuild rows
	t.Helper()
	_, js := streamCheckBus(t, natsURL)
	durable := envoybustest.ClickHouseDurableConfig()
	if _, err := js.AddConsumer(testnatsstream.NotificationsStream, &durable); err != nil {
		t.Fatalf("declare ClickHouse's durable: %v", err)
	}
}

type laneMigrate struct { //nolint:unused,nolintlint // used by the twobuild rows
	*cmdtest.Process
	binary twoBuildExecutable
	file   *twoBuildFile
}

func startLaneMigrate(t *testing.T, binary twoBuildExecutable, dsn, webDist string, fixtureEnv map[string]string) *laneMigrate { //nolint:unused,nolintlint // used by the twobuild rows
	t.Helper()
	environment := map[string]string{
		"DATABASE_URL": dsn, "DISPATCH_WEB_DIST": webDist,
		"DISPATCH_AGENT_TOKEN": dispatchTestAgentToken, "DISPATCH_IDENTITY": "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1", "DISPATCH_NATS_DISABLED": "1",
		"GOMAXPROCS": "2",
	}
	maps.Copy(environment, fixtureEnv)
	cmd := dispatchCommand(t, binary.path, environment, "migrate")
	step := &laneMigrate{binary: binary}
	if binary.input != (twoBuildInput{}) {
		step.file = openTwoBuildCommand(t, binary, cmd)
	}
	step.Process = cmdtest.Start(t, "Dispatch migrate", cmd)
	return step
}

func finishLaneMigrate(t *testing.T, step *laneMigrate, want int) { //nolint:unused,nolintlint // used by the twobuild rows
	t.Helper()
	step.WaitExit(t, "its migrate step")
	if step.file != nil {
		recordTwoBuildCommand(t, step.binary, step.file, step.Cmd)
	}
	releaseProcessExit(t, step.Process, want)
}

func requireLaneMigrate(t *testing.T, db *store.Store, page string, p *laneMigrate) string { //nolint:unused,nolintlint // used by the twobuild rows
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

func writeLanePage(t *testing.T, entryPath string) string { //nolint:unused,nolintlint // used by the twobuild rows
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

func requireEarlierBuildFirst(t *testing.T, db *store.Store, earlierCommit string) { //nolint:unused,nolintlint // used by the twobuild rows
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

func earlierBuildFirst(ctx context.Context, db *store.Store, earlierCommit string) error { //nolint:unused,nolintlint // used by the twobuild rows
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
	if b.heartbeat > 0 {
		quick := map[string]string{"DISPATCH_TEST_PROCESS_HEARTBEAT": b.heartbeat.String()}
		maps.Copy(quick, env)
		env = quick
	}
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

func (b *twoBuilds) launchCurrent(t *testing.T, dsn string, env map[string]string) *dispatchProcess { //nolint:unused,nolintlint // used by the twobuild rows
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
	requireLaneMigrate(t, b.database, page, startLaneMigrate(t, binary, b.databaseURL(t), page, nil))
}

func waitTwoBuildReady(t *testing.T, process *dispatchProcess) { //nolint:unused,nolintlint // used by the twobuild rows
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

func blockAskOf(t *testing.T, p *dispatchProcess, issueKey, blockID string) string {
	t.Helper()
	return listedAskOf(t, p, "/api/v1/issues/"+issueKey+"/asks?state=all", blockID)
}

func listedAskOf(t *testing.T, p *dispatchProcess, listing, blockID string) string {
	t.Helper()
	reading := testwait.ReadingContext(t)
	var id string
	testwait.Until(t, fmt.Sprintf("GET %s to list an ask of the block %s", listing, blockID), func() (string, bool) {
		var asks []blockAsk
		if _, err := tryGetJSON(reading, p, listing, &asks); err != nil {
			failOnAnswer(t, err)
			return err.Error(), false
		}
		for _, ask := range asks {
			if ask.BlockID != nil && *ask.BlockID == blockID {
				id = ask.ID
				return "", true
			}
		}
		return fmt.Sprintf("%+v", asks), false
	})
	return id
}

type blockAsk struct {
	ID      string  `json:"id"`
	BlockID *string `json:"block_id"`
}

func (a blockAsk) String() string {
	if a.BlockID == nil {
		return a.ID + " from no block"
	}
	return a.ID + " from block " + *a.BlockID
}
