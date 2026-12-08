//go:build twobuild

// The supersede fixture a run of the two-build suite selects, and the one path its databases are
// prepared in and its releases observed through. An ordinary run leaves all three of
// DISPATCH_SUPERSEDE_MANIFEST, DISPATCH_SUPERSEDE_BUILDS and DISPATCH_SUPERSEDE_HISTORY unset or
// sets all three empty, and the suite runs as it does without a fixture. An explicit run sets all
// three nonempty: the absolute path of the
// manifest the supersede-fixture command selected (internal/pgmigrate/cmd/supersede-fixture,
// "select"), the absolute path of the directory its "build" wrote each variant into, and the
// history, before-l or from-empty. Its DISPATCH_PREVIOUS_BUILD is that fixture's landed build, the
// base's server holding L and not N, and this tree is the candidate, with the head's synthetic
// files staged into its migrations directory ("stage --variant head") before the test binary
// compiled, so the test binary and every go build it makes hold them on disk, with no overlay.
//
// In an explicit run the lane's database (laneDatabaseAfter), which every row of the previous
// build and its owner lock probe run on, is prepared in the selected history through
// pgmigratetest's preparation and witness, with the fixture's migration-only programs, before any
// release boots on it (supersedeLaneDatabase); and the rollback row (twobuild_supersede_test.go)
// runs that fixture's builds. A selection that is partial or does not hold to what it names fails
// every row that reads it before any release of the fixture boots: it never falls back to an
// ordinary run or to a fresh synthetic pair.

package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

// The variables an explicit supersede run sets nonempty, all three or none.
const (
	supersedeManifestVariable = "DISPATCH_SUPERSEDE_MANIFEST"
	supersedeBuildsVariable   = "DISPATCH_SUPERSEDE_BUILDS"
	supersedeHistoryVariable  = "DISPATCH_SUPERSEDE_HISTORY"
)

// supersedeDriverBinary is the executable a migration-only variant's directory holds (the
// supersede-fixture command's "build").
const supersedeDriverBinary = "supersede-migrate"

// supersedeSelection is an explicit run's fixture: the manifest, read and held to its own
// identity (pgmigratetest.ReadSupersedeFixture), the history it prepares the lane's database in,
// the record of each variant its builds directory holds, each held to its files and the manifest
// (SupersedeFixture.VerifyBuild), and DISPATCH_PREVIOUS_BUILD held to the fixture's landed build,
// or why it is not.
type supersedeSelection struct {
	fixture          pgmigratetest.SupersedeFixture
	history          string
	manifest, builds string
	records          map[string]pgmigratetest.SupersedeBuildRecord
	previous         pgmigratetest.SupersedeBuildRecord
	previousErr      error
}

// supersedeSelected is the run's selection, read once for the test binary: a verification hashes
// every file of each build, the landed server's among them.
var supersedeSelected struct {
	once      sync.Once
	selection *supersedeSelection
	err       error
}

// selectedSupersede answers the explicit run's selection, nil in an ordinary run, and fails the
// test when the selection is partial or refused.
func selectedSupersede(t *testing.T) *supersedeSelection {
	t.Helper()
	supersedeSelected.once.Do(func() {
		supersedeSelected.selection, supersedeSelected.err = readSupersedeSelection()
	})
	if supersedeSelected.err != nil {
		t.Fatal(supersedeSelected.err)
	}
	return supersedeSelected.selection
}

// readSupersedeSelection reads the three variables. All unset or all empty is an ordinary run
// (nil), including a skipped GitHub Actions fixture step's empty outputs. Otherwise it refuses a
// selection that leaves one unset or empty; a manifest or builds directory that is no absolute
// path; a manifest ReadSupersedeFixture refuses; a history the fixture does not
// prepare, or from-empty over shared real migrations that differ (SupersedeFixture.History); a
// variant the builds directory does not hold complete; and this tree's migrations where they are
// not the candidate's that select read with the head's synthetic files staged.
func readSupersedeSelection() (*supersedeSelection, error) {
	names := []string{supersedeManifestVariable, supersedeBuildsVariable, supersedeHistoryVariable}
	values := map[string]string{}
	var set, unset, empty []string
	for _, name := range names {
		value, ok := os.LookupEnv(name)
		switch {
		case !ok:
			unset = append(unset, name)
		case strings.TrimSpace(value) == "":
			empty = append(empty, name)
		default:
			set = append(set, name)
			values[name] = value
		}
	}
	if len(unset) == len(names) || len(empty) == len(names) {
		return nil, nil
	}
	if len(set) != len(names) {
		return nil, fmt.Errorf("an explicit supersede fixture run sets all three of %s nonempty, and an ordinary run leaves all three unset or sets all three empty: set %v, unset %v, empty %v. No release of the fixture boots on a partial selection, and it is not read as an ordinary run",
			strings.Join(names, ", "), set, unset, empty)
	}
	s := &supersedeSelection{
		manifest: values[supersedeManifestVariable], builds: values[supersedeBuildsVariable], history: values[supersedeHistoryVariable],
		records: map[string]pgmigratetest.SupersedeBuildRecord{},
	}
	for _, path := range []struct{ name, value string }{{supersedeManifestVariable, s.manifest}, {supersedeBuildsVariable, s.builds}} {
		if !filepath.IsAbs(path.value) {
			return nil, fmt.Errorf("%s=%s is no absolute path: name the selected fixture's file by its absolute path, since a build or a process may read it from another directory", path.name, path.value)
		}
	}
	text, err := os.ReadFile(s.manifest)
	if err != nil {
		return nil, fmt.Errorf("%s: read the supersede fixture's manifest: %w", supersedeManifestVariable, err)
	}
	if s.fixture, err = pgmigratetest.ReadSupersedeFixture(text); err != nil {
		return nil, fmt.Errorf("%s=%s: %w", supersedeManifestVariable, s.manifest, err)
	}
	if _, err := s.fixture.History(s.history); err != nil {
		return nil, fmt.Errorf("%s=%s: %w", supersedeHistoryVariable, s.history, err)
	}
	for _, variant := range s.fixture.BuiltVariants() {
		record, err := s.fixture.VerifyBuild(s.path(variant), variant)
		if err != nil {
			return nil, fmt.Errorf("%s=%s: %w", supersedeBuildsVariable, s.builds, err)
		}
		s.records[variant] = record
	}
	if err := requireStagedHead(s.fixture, s.manifest); err != nil {
		return nil, err
	}
	if dir, ok := os.LookupEnv(previousBuildVariable); ok && dir != "" {
		s.previous, s.previousErr = s.fixture.VerifyBuild(dir, pgmigratetest.SupersedeLanded)
	}
	return s, nil
}

// requireStagedHead holds this tree's migrations directory, which the test binary and every build
// it makes compile, to the head the fixture names: each synthetic file the head holds is there,
// with the fixture's text, and the real migrations beside them are the candidate's that select
// read (SupersedeMigrationsDigest).
func requireStagedHead(f pgmigratetest.SupersedeFixture, manifest string) error {
	dir, err := filepath.Abs(filepath.Join("..", "..", filepath.FromSlash(pgmigratetest.SupersedeStoreMigrations)))
	if err != nil {
		return err
	}
	files, err := pgmigratetest.SupersedeMigrationFiles(os.DirFS(dir), ".")
	if err != nil {
		return fmt.Errorf("read this tree's migrations: %w", err)
	}
	staged, err := f.Files(pgmigratetest.SupersedeHead)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(staged)) {
		text, held := files[name]
		switch {
		case !held:
			return fmt.Errorf("this tree's %s holds no %s, which the head of the supersede fixture %s holds: stage it before the test binary compiles: supersede-fixture stage --manifest %s --variant %s --into %s",
				dir, name, f.ID, manifest, pgmigratetest.SupersedeHead, dir)
		case string(text) != staged[name]:
			return fmt.Errorf("this tree's %s holds %s with other text than the supersede fixture %s's", dir, name, f.ID)
		}
	}
	for name := range f.Synthetic {
		delete(files, name)
	}
	if digest := pgmigratetest.SupersedeMigrationsDigest(files); digest != f.Candidate.Migrations {
		return fmt.Errorf("this tree's real migrations in %s digest to %s, and the supersede fixture %s was selected over the candidate %s, whose migrations digest to %s: run the suite in the tree select read",
			dir, digest, f.ID, f.Candidate.Commit, f.Candidate.Migrations)
	}
	return nil
}

// path is the directory of variant under the selection's builds directory, or a part of it.
func (s *supersedeSelection) path(variant string, parts ...string) string {
	return filepath.Join(append([]string{s.builds, variant}, parts...)...)
}

// drivers are the fixture's two migration-only programs.
func (s *supersedeSelection) drivers() supersedeDrivers {
	return supersedeDrivers{
		old:  s.path(pgmigratetest.SupersedeOldDriver, supersedeDriverBinary),
		head: s.path(pgmigratetest.SupersedeHeadDriver, supersedeDriverBinary),
	}
}

// key names what a database prepared with s holds and what a probe of it answers: the manifest's
// id, which moves with the pair, the base and the candidate, the case and every variant's
// identity, and beside it the pair, the history, the commits, the case's checksum, the builds and
// each verified build's identity, so no template or probe answer is reused across any of them.
func (s *supersedeSelection) key() string {
	f := s.fixture
	var identities []string
	for _, variant := range slices.Sorted(maps.Keys(s.records)) {
		identities = append(identities, variant+" "+s.records[variant].Identity)
	}
	return fmt.Sprintf("the supersede fixture %s (the %s pair of N %s superseding L %s, case sha256:%s), history %s, base %s, candidate %s (migrations %s), builds %s [%s], landed previous build %s",
		f.ID, f.Pair, f.Superseding.Name, f.Landed.Name, f.Case().Checksum(), s.history, f.Base.Commit, f.Candidate.Commit, f.Candidate.Migrations,
		s.builds, strings.Join(identities, ", "), s.previous.Identity)
}

// supersedeDrivers are the two migration-only programs a fixture's database is prepared with:
// old, the base's, which migrates through a version, and head, the candidate's, which migrates
// with every migration the head holds, or, given a version, through that version alone. Neither
// starts a server. candidatePrefix has head migrate through the version before L in old's place,
// with the candidate's own reader and real migrations. The extra previous-release row
// (twobuild_supersede_test.go) sets it in every ordinary run: the previous release migrated the
// empty database, so its recorded texts are the previous release's, which the base's reader may
// refuse after a permitted edit or rename. Every fixture history leaves it unset, so the base's
// program migrates the prefix there.
type supersedeDrivers struct {
	old, head       string
	candidatePrefix bool
}

// runSupersedeDriver runs binary, a migration-only program, over url with arguments, its
// environment DATABASE_URL alone, and logs the line it printed under name.
func runSupersedeDriver(ctx context.Context, t *testing.T, name, what, binary, url string, arguments ...string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, arguments...)
	cmd.Dir, cmd.Env = t.TempDir(), []string{"DATABASE_URL=" + url}
	started := time.Now()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s (%s %v): %w\n%s", what, binary, arguments, err, out)
	}
	t.Logf("%s: %s %v: %s (%s)", name, what, arguments, strings.TrimSpace(string(out)), time.Since(started).Round(time.Millisecond))
	return nil
}

// supersedeRun is one database prepared in one history of a fixture, and its witness
// (pgmigratetest.SupersedeWitness): every check of the preparation and of each release observed
// on it, each a pass or a failure that stops nothing, until the verdict. name is what its log
// lines and failures call it.
type supersedeRun struct {
	fixture  pgmigratetest.SupersedeFixture
	name     string
	conn     *pgx.Conn
	witness  *pgmigratetest.SupersedeWitness
	client   *http.Client
	logged   int
	finished bool
}

// prepareSupersedeRun prepares the database url names, reached through conn, in f's history with
// drivers (pgmigratetest.PrepareSupersedeWitness): the base's program through the version before L
// (the candidate's, where drivers.candidatePrefix is set), the seed, and the head's, over before-l;
// the head's and the seed over from-empty; no release starts. Each program's log line names the
// side and commit whose program it ran. It answers an error only where the database cannot be
// prepared, since then N is not installed and no release may boot on it; a check that failed is
// logged and kept for the verdict.
//
// The extra previous-release row sets drivers.candidatePrefix in every ordinary run, using the
// candidate's own reader and real migrations for the prefix. The previous release migrated the
// empty database, so its recorded texts are the previous release's, which the base's reader may
// refuse after a permitted edit or rename. The fixture histories keep the base's program.
func prepareSupersedeRun(t *testing.T, f pgmigratetest.SupersedeFixture, history, name string, drivers supersedeDrivers, url string, conn *pgx.Conn) (*supersedeRun, error) {
	t.Helper()
	prefix, prefixSource := drivers.old, "the base "+f.Base.Commit
	if drivers.candidatePrefix {
		prefix, prefixSource = drivers.head, "the candidate "+f.Candidate.Commit
	}
	steps := pgmigratetest.SupersedeSteps{
		Through: func(ctx context.Context, version int) error {
			return runSupersedeDriver(ctx, t, name, prefixSource+"'s migration-only program", prefix, url, strconv.Itoa(version))
		},
		Head: func(ctx context.Context) error {
			return runSupersedeDriver(ctx, t, name, "the candidate "+f.Candidate.Commit+"'s migration-only program", drivers.head, url)
		},
		Exec: func(ctx context.Context, statement string) error {
			_, err := conn.Exec(ctx, statement)
			return err
		},
	}
	witness, err := pgmigratetest.PrepareSupersedeWitness(context.Background(), f, history, steps, conn)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	r := &supersedeRun{
		fixture: f, name: name, conn: conn, witness: witness,
		client: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{}},
	}
	t.Logf("%s: prepared the database %s (oid %d) of the fixture %s, with no release started", name, witness.Database, witness.DatabaseOID, f.ID)
	r.log(t)
	return r, nil
}

// observe records release, one of landed, plain and head, serving on the run's database as p
// (SupersedeWitness.Observe): the commit its /healthz answers, for landed each of the case's
// probes, read on the shared agent bearer, then the skip's rows and every schema_migrations row again.
func (r *supersedeRun) observe(t *testing.T, release string, p *dispatchProcess) {
	t.Helper()
	if err := r.witness.Observe(context.Background(), r.fixture, r.conn, release, r.client, p.url(""), agentBearer()); err != nil {
		t.Fatalf("%s: observe the %s release: %v", r.name, release, err)
	}
	r.log(t)
}

// finalize is the run's verdict (SupersedeWitness.Finalize), reached once the last release has
// booted: an error naming every failed check of every step, the preparation's among them, or nil.
func (r *supersedeRun) finalize(t *testing.T) error {
	t.Helper()
	err := r.witness.Finalize(context.Background(), r.fixture, r.conn)
	r.finish(t)
	return err
}

// requireNoFailedCheck fails t with each failed check of the run, for a row whose releases are not
// the fixture's own, which Finalize holds to the fixture's order.
func (r *supersedeRun) requireNoFailedCheck(t *testing.T) {
	t.Helper()
	r.finish(t)
	for _, check := range r.witness.Failures() {
		t.Errorf("%s: %s: %s: %s", r.name, check.Step, check.Check, check.Detail)
	}
}

func (r *supersedeRun) finish(t *testing.T) {
	t.Helper()
	r.finished = true
	r.client.CloseIdleConnections()
	r.log(t)
	order := make([]string, len(r.witness.Observations))
	for i, observation := range r.witness.Observations {
		commit := "null"
		if observation.Commit != nil {
			commit = *observation.Commit
		}
		order[i] = observation.Release + " (" + commit + ")"
	}
	t.Logf("%s: %d checks, %d failed, over the releases observed in order %v", r.name, len(r.witness.Checks), len(r.witness.Failures()), order)
}

// unfinished, deferred once the run is prepared, fails t with every check that failed where the
// run stopped before its verdict, as where a release did not boot: a failure the preparation or an
// observation recorded is never lost behind the one that stopped the run.
func (r *supersedeRun) unfinished(t *testing.T) {
	if r.finished {
		return
	}
	r.client.CloseIdleConnections()
	failures := r.witness.Failures()
	if len(failures) == 0 {
		t.Logf("%s: the run stopped before its verdict, with no check failed before it stopped", r.name)
		return
	}
	lines := make([]string, len(failures))
	for i, check := range failures {
		lines[i] = fmt.Sprintf("%s: %s: %s", check.Step, check.Check, check.Detail)
	}
	t.Errorf("%s: the run stopped before its verdict, and its witness had recorded %d failed checks:\n%s", r.name, len(failures), strings.Join(lines, "\n"))
}

// log logs each check the witness recorded since the last call.
func (r *supersedeRun) log(t *testing.T) {
	t.Helper()
	for _, check := range r.witness.Checks[r.logged:] {
		verdict := "passed"
		if !check.Passed {
			verdict = "FAILED"
		}
		t.Logf("%s: %s: %s: %s: %s", r.name, check.Step, check.Check, verdict, check.Detail)
	}
	r.logged = len(r.witness.Checks)
}

// supersedeBootOrder is the order the releases boot in over a database prepared in history: over
// before-l the release holding L first, then the head; over from-empty the head first, then the
// release holding L, then the head again. plain, the synthetic pair's release holding neither L
// nor N, boots after the release holding L where asked for.
func supersedeBootOrder(history string, plain bool) []string {
	old := []string{pgmigratetest.SupersedeLanded}
	if plain {
		old = append(old, pgmigratetest.SupersedePlain)
	}
	if history == pgmigratetest.SupersedeFromEmpty {
		return slices.Concat([]string{pgmigratetest.SupersedeHead}, old, []string{pgmigratetest.SupersedeHead})
	}
	return append(old, pgmigratetest.SupersedeHead)
}

// supersedeLaneDatabase is laneDatabase for build, an explicit run's landed build, and current,
// this tree's envoy-dispatch, in the selected history. The fixture's migration-only programs
// prepare the template's empty database, with the case's rows, before any release boots on it
// (prepareSupersedeRun). Then the releases boot alone on it in the history's order on laneBoots'
// NATS server and page (supersedeBootOrder): over before-l the landed build first, which publishes
// the lane's page first and writes the suite's rows (seedThroughTheEarlierBuild), then this tree;
// over from-empty this tree first, which publishes the page first, then the landed build, which
// writes the suite's rows, then this tree again. Each release is observed while it serves, the
// landed build before it writes, so its probes read the case's rows alone, and the template is made
// only where the witness's verdict passes. The arrival mark is cleared after the boots, as
// laneDatabase clears it.
func supersedeLaneDatabase(t *testing.T, build previousBuild, current string) *store.Store {
	t.Helper()
	selection := build.supersede
	return storetest.OpenFrom(t, build.laneKey(), func(url string) error {
		f, history := selection.fixture, selection.history
		name := "the lane's database, history " + history
		t.Logf("%s: %s; the previous build %s is its landed build %s of the base %s", name, selection.key(), build.dir, selection.previous.Identity, selection.previous.Commit)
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
		run, err := prepareSupersedeRun(t, f, history, name, selection.drivers(), url, conn)
		if err != nil {
			return err
		}
		defer run.unfinished(t)
		boot := laneBoots(t, url)
		for _, release := range supersedeBootOrder(history, false) {
			binary := current
			if release == pgmigratetest.SupersedeLanded {
				binary = build.path("envoy-dispatch")
			}
			p := boot(binary)
			run.observe(t, release, p)
			if release == pgmigratetest.SupersedeLanded {
				seedThroughTheEarlierBuild(t, p, url)
			}
			stop(t, p)
		}
		if err := run.finalize(t); err != nil {
			return err
		}
		_, err = conn.Exec(ctx, "delete from owner_lock_legacy_mark")
		return err
	})
}
