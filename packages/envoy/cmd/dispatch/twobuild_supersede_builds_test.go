//go:build twobuild

// The builds the supersede rollback row (twobuild_supersede_test.go) boots and runs. Both old
// releases use the base's own code, the commit DISPATCH_MIGRATION_BASE names, taken out of the
// repository with git archive and built where it was extracted. Build overlays add the shared
// fixture's before to both old releases, and L to the L-only release, without changing their
// readers. The head is this tree with before, L and N, added the same way. Neither tree's files
// on disk are written. The extraction, the fixture's names, the overlays, the base's build
// environment and its migration-only program are pgmigratetest's, which the supersede-fixture
// command builds CI's fixture with too.

package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// migrationBaseVariable names the commit the L-only release is built from: the base the run's tree
// lands onto, the commit .github/scripts/edited-migrations-base.sh prints, which CI hands the
// store's apply-order test under the same name. That is a pull request's base branch head, a
// stacked branch's parent before it is retargeted, and main once it is retargeted or merges main
// forward. It has no default, and no build of this tree stands in for it: unset, the row skips
// outside CI and fails in CI (testdb.SkipOutsideCI), as the apply-order test does; set but empty,
// or naming no commit that is a base of this tree, it fails.
const migrationBaseVariable = "DISPATCH_MIGRATION_BASE"

// supersedeRelease is one build the row boots: what a log line and a failure call it, its
// binary, the web app it serves, and the commit its /healthz names, empty for this tree's
// unstamped builds, whose /healthz names null.
type supersedeRelease struct {
	name, binary, webDist, commit string
}

// supersedeRowsBuilds is the base's full sha, the shared fixture at versions above both trees'
// migrations, and every build of the row: this tree with all three files (head), the base's server
// with before alone (plainBase), the base's server with before and L (landedBase) and the base's
// migration-only program (migrateThrough). The real migration directories remain available for
// history (c)'s shared-file comparison.
type supersedeRowsBuilds struct {
	base                           string
	baseMigrations, headMigrations string
	before, landed, superseding    pgmigrate.Migration
	head, plainBase, landedBase    supersedeRelease
	migrateThrough                 string
}

// supersedeRowsBuildsOf makes every build of the row, each serving page, and logs what each is:
// the base's full sha and the tree id of its packages/envoy, and each fixture file's name and
// checksum and the builds that hold it.
func supersedeRowsBuildsOf(t *testing.T, page string) supersedeRowsBuilds {
	t.Helper()
	root, base := migrationBase(t)
	baseTree := extractBase(t, root, base)
	thisTreeStore, err := filepath.Abs(filepath.Join("..", "..", pgmigratetest.SupersedeStoreMigrations))
	if err != nil {
		t.Fatal(err)
	}
	baseStore := filepath.Join(baseTree, pgmigratetest.SupersedeStoreMigrations)
	var sets [][]pgmigrate.Migration
	for _, dir := range []string{baseStore, thisTreeStore} {
		set, err := pgmigrate.Load(os.DirFS(filepath.Dir(dir)), filepath.Base(dir))
		if err != nil {
			t.Fatalf("load the migrations of %s: %v", dir, err)
		}
		if len(set) == 0 {
			t.Fatalf("%s holds no migrations", dir)
		}
		sets = append(sets, set)
	}
	names, err := pgmigratetest.SupersedeRowsNames(sets...)
	if err != nil {
		t.Fatal(err)
	}
	files := pgmigratetest.SupersedeRowsFiles(names[0], names[1], names[2])
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatalf("write fixture migration %s: %v", name, err)
		}
	}
	fixture, err := pgmigrate.Load(os.DirFS(dir), ".")
	if err != nil {
		t.Fatalf("load supersede rows fixture: %v", err)
	}
	holders := []string{"both base servers, the base's migration-only program, and this tree's head", "the base's L-only server and migration-only program, and this tree's head", "this tree's head alone"}
	for i, migration := range fixture {
		t.Logf("fixture %s: checksum %s, recorded as %s; held by %s", migration.Name, migration.Checksum, migration.RecordedIdentity(), holders[i])
	}

	// Each build's time is the time this call took, a memoised build's wait included, so a run's
	// log says what each variant adds to the job.
	timed := func(what string, build func() string) string {
		t.Helper()
		started := time.Now()
		binary := build()
		t.Logf("build time: %s took %s (%s)", what, time.Since(started).Round(time.Millisecond), binary)
		return binary
	}
	builds := supersedeRowsBuilds{
		base: base, baseMigrations: baseStore, headMigrations: thisTreeStore,
		before: fixture[0], landed: fixture[1], superseding: fixture[2],
	}
	builds.head = supersedeRelease{name: "this tree's head, holding before, L and N", webDist: page}
	builds.head.binary = timed(builds.head.name, func() string {
		return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch-supersede-head", Flags: []string{"-overlay", fixtureOverlay(t, "head", thisTreeStore, files, names[:], nil)}})
	})
	baseEnv, err := pgmigratetest.SupersedeTreeEnv(baseTree, os.Environ())
	if err != nil {
		t.Fatalf("the base's builds: %v", err)
	}
	stamp := []string{"-ldflags", "-X main.buildCommit=" + base}
	builds.plainBase = supersedeRelease{
		name:    "the base " + base + "'s server, holding before alone and neither L nor N",
		webDist: page,
		commit:  base,
	}
	builds.plainBase.binary = timed(builds.plainBase.name, func() string {
		return cmdtest.BuildCommand(t, cmdtest.Command{
			Name: "envoy-dispatch-base-before", Dir: baseTree, Target: "./cmd/dispatch", Env: baseEnv,
			Flags: append([]string{"-overlay", fixtureOverlay(t, "the base's before-only server", baseStore, files, names[:1], nil)}, stamp...),
		})
	})
	builds.landedBase = supersedeRelease{
		name:    "the base " + base + "'s server, holding before and L and not N (the L-only release)",
		webDist: page,
		commit:  base,
	}
	builds.landedBase.binary = timed(builds.landedBase.name, func() string {
		return cmdtest.BuildCommand(t, cmdtest.Command{
			Name: "envoy-dispatch-base-landed", Dir: baseTree, Target: "./cmd/dispatch", Env: baseEnv,
			Flags: append([]string{"-overlay", fixtureOverlay(t, "the base's server", baseStore, files, names[:2], nil)}, stamp...),
		})
	})
	// The base's migration-only program imports the store of the module the base's go.mod declares,
	// and the base must hold what it calls, or the row fails naming the function.
	goMod, err := os.ReadFile(filepath.Join(baseTree, "go.mod"))
	if err != nil {
		t.Fatalf("read the base's go.mod: %v", err)
	}
	module, err := pgmigratetest.SupersedeModulePath(goMod)
	if err != nil {
		t.Fatalf("the base's go.mod: %v", err)
	}
	store, err := pgmigratetest.SupersedeStoreFiles(baseTree)
	if err != nil {
		t.Fatalf("the base: %v", err)
	}
	if err := pgmigratetest.CheckSupersedeStoreAPI(store, false); err != nil {
		t.Fatalf("the base %s: %v", base, err)
	}
	program := map[string]string{filepath.Join(baseTree, pgmigratetest.SupersedeOldDriverPackage, "main.go"): pgmigratetest.SupersedeDriverSource(module, false)}
	builds.migrateThrough = timed("the base's migration-only program", func() string {
		return cmdtest.BuildCommand(t, cmdtest.Command{
			Name: "dispatch-supersede-migrate-through-base", Dir: baseTree, Target: "./" + pgmigratetest.SupersedeOldDriverPackage, Env: baseEnv,
			Flags: []string{"-overlay", fixtureOverlay(t, "the base's migration-only program", baseStore, files, names[:2], program)},
		})
	})
	t.Logf("builds: %s; %s; %s; both base servers stamped %s; the base's migration-only program %s, the store of %s (module %s) with before and L",
		builds.head.name, builds.plainBase.name, builds.landedBase.name, base, builds.migrateThrough, base, module)
	return builds
}

// migrationBase answers the checkout's root and the full sha of the commit migrationBaseVariable
// names. Unset, it skips the test outside CI and fails it in CI (testdb.SkipOutsideCI). It fails
// the test when the variable is empty, names no commit the checkout holds, names HEAD itself,
// whose code is this tree's, or names a commit that is not an ancestor of HEAD, which no tree
// landing on it ran before.
func migrationBase(t *testing.T) (string, string) {
	t.Helper()
	named, set := os.LookupEnv(migrationBaseVariable)
	if !set {
		testdb.SkipOutsideCI(t, "%s names no commit: set it to the base this tree lands onto, which the L-only release is built from: "+
			"what .github/scripts/edited-migrations-base.sh prints, a pull request's base branch head (a stacked branch's parent before it is retargeted), "+
			"or git merge-base HEAD origin/main once it is retargeted or merges main forward", migrationBaseVariable)
	}
	named = strings.TrimSpace(named)
	if named == "" {
		t.Fatalf("%s is set but empty: name the base this tree lands onto, which the L-only release is built from", migrationBaseVariable)
	}
	here, err := os.Getwd()
	if err != nil {
		t.Fatalf("find the package's directory: %v", err)
	}
	root, err := supersedeGit(here, "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatalf("find the checkout this test runs in: %v", err)
	}
	commit, err := supersedeGit(root, "rev-parse", "--verify", "--quiet", named+"^{commit}")
	if err != nil {
		t.Fatalf("%s=%s names no commit this checkout holds; fetch it first: %v", migrationBaseVariable, named, err)
	}
	head, err := supersedeGit(root, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if commit == head {
		t.Fatalf("%s=%s is HEAD itself, whose code is this tree's: name the base this tree lands onto", migrationBaseVariable, named)
	}
	ancestor := exec.Command("git", "merge-base", "--is-ancestor", commit, head)
	ancestor.Dir = root
	if out, err := ancestor.CombinedOutput(); err != nil {
		t.Fatalf("%s=%s (%s) is not an ancestor of HEAD %s, so it is no base this tree lands onto: git merge-base --is-ancestor: %v %s",
			migrationBaseVariable, named, commit, head, err, out)
	}
	t.Logf("the base: %s=%s, commit %s, an ancestor of HEAD %s", migrationBaseVariable, named, commit, head)
	return root, commit
}

// supersedeGit runs git in dir, which a test names (docs/testing.md, "A test that starts jj or
// git names a working directory"), and answers its trimmed standard output.
func supersedeGit(dir string, args ...string) (string, error) {
	var stderr strings.Builder
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// extractBase writes packages/envoy of commit, as git archive answers it, under a directory of the
// test's own, and answers that packages/envoy (pgmigratetest.ExtractSupersedeSource). It holds its
// own go.work, so it builds as a module of its own, as the server image builds it.
func extractBase(t *testing.T, root, commit string) string {
	t.Helper()
	started := time.Now()
	extracted, err := pgmigratetest.ExtractSupersedeSource(root, commit, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree, err := supersedeGit(root, "rev-parse", commit+":packages/envoy")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the base's source: git archive %s packages/envoy (tree %s), extracted unchanged into %s in %s",
		commit, tree, extracted, time.Since(started).Round(time.Millisecond))
	return extracted
}

// sharedMigrationDifferences compares the real migration files on disk, not the synthetic files
// added only by build overlays. It returns every shared filename whose bytes differ, in name
// order; additions and removals are logged but are not shared files. The caller decides whether
// differences skip its history or fail it. History (b) needs no comparison: the base's runner
// applies its own texts and the head accepts those rows through replaces lines.
func sharedMigrationDifferences(t *testing.T, base, baseStore, thisTreeStore string) []string {
	t.Helper()
	var files [2]map[string][]byte
	for i, dir := range []string{baseStore, thisTreeStore} {
		read, err := pgmigratetest.SupersedeMigrationFiles(os.DirFS(dir), ".")
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		files[i] = read
	}
	differ, added, removed := pgmigratetest.SupersedeSharedDifferences(files[0], files[1])
	shared := 0
	for name := range files[0] {
		if _, ok := files[1][name]; ok {
			shared++
		}
	}
	t.Logf("real migrations: the base %s holds %d files (digest %s), this tree %d (digest %s); %d shared files, differing: %v; this tree's alone: %v; the base's alone: %v",
		base, len(files[0]), pgmigratetest.SupersedeMigrationsDigest(files[0]), len(files[1]), pgmigratetest.SupersedeMigrationsDigest(files[1]), shared, differ, added, removed)
	return differ
}

// fixtureOverlay writes a go build -overlay file that adds each of names, the fixture files of
// files, to the migrations directory migrations, and each path of more with its text, and answers
// its path (pgmigratetest.WriteSupersedeOverlay). It fails the test when a path it would add exists
// on disk: an overlay that replaced a real file would change the tree it builds.
func fixtureOverlay(t *testing.T, build, migrations string, files map[string]string, names []string, more map[string]string) string {
	t.Helper()
	add := maps.Clone(more)
	if add == nil {
		add = map[string]string{}
	}
	for _, name := range names {
		add[filepath.Join(migrations, name)] = files[name]
	}
	overlay, err := pgmigratetest.WriteSupersedeOverlay(t.TempDir(), add)
	if err != nil {
		t.Fatalf("%s's overlay: %v", build, err)
	}
	return overlay
}

// migrateThroughWithBase runs the base's migration-only program over url through version, and
// answers an error unless it exits 0 having recorded before and neither L nor N: the prefix the
// base's own runner leaves, with no server started.
func (b supersedeRowsBuilds) migrateThroughWithBase(t *testing.T, kind, url string, conn *pgx.Conn, version int) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.migrateThrough, strconv.Itoa(version))
	cmd.Dir, cmd.Env = t.TempDir(), []string{"DATABASE_URL=" + url}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("the base %s's migration-only program: %w\n%s", b.base, err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var recorded []int
	if err := conn.QueryRow(ctx, `select coalesce(array_agg(version order by version), '{}') from schema_migrations where version = any($1)`,
		[]int{b.before.Version, b.landed.Version, b.superseding.Version}).Scan(&recorded); err != nil {
		return fmt.Errorf("read the fixture's recorded versions: %w", err)
	}
	if !slices.Equal(recorded, []int{b.before.Version}) {
		return fmt.Errorf("after the base's runner migrated through %d, schema_migrations records the fixture's versions %v; want %d (before) alone", version, recorded, b.before.Version)
	}
	t.Logf("%s: the base %s's store migrated through %d with no server (%d output lines, the last %q); of the fixture it records %v, before alone",
		kind, b.base, version, len(lines), lines[len(lines)-1], recorded)
	return nil
}
