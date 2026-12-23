//go:build twobuild

// The migration half of the two-build suite: a release boots over a database the next release's
// runner has booted, as a rolling update and the auto-deployer's version-only rollback need, and as
// this lane needs once a release that judges the applied text is the previous build
// (the package documentation of internal/pgmigrate).

package main

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/testcheckout"
)

// editedMigration is the shipped migration the next release edits in place. attributionRule is
// the one #4466 edited in place, a comment scrub, before the runners judged identities: the lane
// row edits it again, as the next such pull request would.
const (
	editedMigration = "0001_init.up.sql"
	attributionRule = "20261105070440_pull_request_heads_attribution_rule.up.sql"
)

// laterTextMigrations are the three shipped migrations whose statements an edit before the
// statement rule changed, and whose runner therefore records a later text of their chain than their
// first, the one legion-envoy-v40.30.0 holds (store's earlierTexts).
var laterTextMigrations = []string{
	"20261202072449_search_text_versions_spec.up.sql",
	"20261203165018_question_map_revisions.up.sql",
	"20261205112557_reference_excerpt_owed.up.sql",
}

// editedFile is one migration nextRelease edits: N's file as N's runner loads it (pgmigrate.Load),
// and N+1's text of it.
type editedFile struct {
	release pgmigrate.Migration
	edited  []byte
}

// nextReleaseVariable names the directory of this tree's next releases that a Bazel target holds
// (dispatch_next_release_build, packages/envoy/scripts/defs.bzl): for each set of migrations a row
// edits, a directory named by their file names joined with commas, which holds release N+1's
// envoy-dispatch, built from this tree with each of them edited, and each edited file, and beside
// it <set>.left-out, the names of the baselines that build left out. The target's runner
// (packages/envoy/scripts/dispatch-build-test.sh --declare) names it by its absolute path.
const nextReleaseVariable = "DISPATCH_NEXT_RELEASE_BUILDS"

// nextRelease is release N+1: this tree, N, with each of names edited in place as a pull request
// edits a shipped migration, declaring N's identity of the file in the replaces line the pre-merge
// check requires (pgmigrate.CheckEdits). It answers the binary and, in the order of names, each
// file as N loads it with N+1's text of it. The binary is the one the target declares
// (nextReleaseVariable), whose edited files must be the texts this row edits them to; with none
// declared, it is built here with go build -overlay, so the checkout is not changed. Either build
// leaves out each baseline that covers an edited file (an overlay's Replace entry of "" deletes a
// file, go help buildflag): a database N+1 migrates from empty then applies each edited file and
// records N+1's runner's rows of them, which are what a test reads, where it would otherwise take
// the baseline's pinned rows and apply none of them.
func nextRelease(t *testing.T, names ...string) (twoBuildExecutable, []editedFile) {
	t.Helper()
	set, err := pgmigrate.Load(os.DirFS(filepath.Join("..", "..", "internal", "dispatch", "store")), "migrations")
	if err != nil {
		t.Fatalf("load this tree's migrations: %v", err)
	}
	var files []editedFile
	editedVersions := map[int]bool{}
	for _, name := range names {
		index := slices.IndexFunc(set, func(m pgmigrate.Migration) bool { return m.Name == name })
		if index < 0 {
			t.Fatalf("this tree has no migration %s", name)
		}
		release := set[index]
		edited := []byte(release.SQL + "\n-- an edit of release N+1\n-- replaces: " + release.Identity().String() + "\n")
		files = append(files, editedFile{release: release, edited: edited})
		editedVersions[release.Version] = true
	}
	var leftOut []string
	for _, migration := range set {
		if migration.Baseline != nil && slices.ContainsFunc(migration.Baseline.Covers, func(covered pgmigrate.Covered) bool { return editedVersions[covered.Version] }) {
			leftOut = append(leftOut, migration.Name)
		}
	}
	current := currentTwoBuildExecutable(t)
	current.input.Control = "migration-overlay"
	if builds, declared := os.LookupEnv(nextReleaseVariable); declared {
		variant := filepath.Join(builds, strings.Join(names, ","))
		for _, file := range files {
			got, err := os.ReadFile(filepath.Join(variant, file.release.Name))
			if err != nil {
				t.Fatalf("%s holds no next release editing %s: %v", nextReleaseVariable, strings.Join(names, ", "), err)
			}
			if string(got) != string(file.edited) {
				t.Fatalf("the declared next release's %s is not the text this row edits it to:\n%s\nwant:\n%s", file.release.Name, got, file.edited)
			}
		}
		got, err := os.ReadFile(variant + ".left-out")
		if err != nil {
			t.Fatalf("%s holds no list of the baselines the next release editing %s left out: %v", nextReleaseVariable, strings.Join(names, ", "), err)
		}
		if gotLeftOut := strings.Fields(string(got)); !slices.Equal(gotLeftOut, leftOut) {
			t.Fatalf("the declared next release left out the baselines %v; this row leaves out %v", gotLeftOut, leftOut)
		}
		current.path = filepath.Join(variant, "envoy-dispatch")
		return current, files
	}
	dir := t.TempDir()
	replace := map[string]string{}
	for _, file := range files {
		// The overlay's key is the migration in the checkout, where cmdtest's go build reads it:
		// under Bazel the working directory is the runfiles tree, whose path no build reads.
		source := testcheckout.In(t, filepath.Join("..", "..", "internal", "dispatch", "store", "migrations", file.release.Name))
		replacement := filepath.Join(dir, file.release.Name)
		if err := os.WriteFile(replacement, file.edited, 0o644); err != nil {
			t.Fatal(err)
		}
		replace[source] = replacement
	}
	for _, name := range leftOut {
		replace[testcheckout.In(t, filepath.Join("..", "..", "internal", "dispatch", "store", "migrations", name))] = ""
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	overlayFile := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayFile, overlay, 0o644); err != nil {
		t.Fatal(err)
	}
	command := cmdtest.StampedCommand("envoy-dispatch-next", current.stamp, serverTag)
	command.Flags = append(command.Flags, "-overlay", overlayFile)
	current.path = cmdtest.BuildCommand(t, command)
	return current, files
}

// accepts says whether m accepts the applied text whose sha256 is checksum: its own text, or one a
// replaces line of it names.
func accepts(m pgmigrate.Migration, checksum string) bool {
	return checksum == m.Checksum || slices.ContainsFunc(m.Replaces, func(replaced pgmigrate.Identity) bool { return replaced.Checksum == checksum })
}

// appliedTextRefusal is how m's runner refuses a row of m's version that records m's first identity
// (Migration.RecordedIdentity) and the applied text whose sha256 is applied, a text m does not
// accept: the sentence names the row, m's own identity and each replaces line m has.
func appliedTextRefusal(m pgmigrate.Migration, applied string) string {
	declared := ""
	if len(m.Replaces) > 0 {
		names := make([]string, len(m.Replaces))
		for i, replaced := range m.Replaces {
			names[i] = replaced.String()
		}
		declared = ", whose replaces lines name only " + strings.Join(names, ", ")
	}
	version := strconv.Itoa(m.Version)
	return "version " + version + " is recorded as " + m.RecordedIdentity().String() + ", which this build's file of version " + version + ", " + m.Identity().String() + declared + ", accepts, but the text applied under it has sha256 " + applied
}

// refusedBoot starts binary on the database url names and requires it to refuse to start: exit 1,
// with want in its output.
func refusedBoot(t *testing.T, b *twoBuilds, url, binary, which, want string) {
	t.Helper()
	options := b.options(nil)
	options.Binary = binary
	refused := startDispatchProcessWith(t, url, options)
	refused.WaitExit(t, which)
	output := refused.Output.String()
	if code := refused.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("%s exited %d; want 1, a refusal", which, code)
	}
	if !strings.Contains(output, want) {
		t.Errorf("%s: the output does not say %q:\n%s", which, want, output)
	}
}

// Release N is this tree, and N+1 the next release (nextRelease). The previous build migrated
// the lane's starting database from empty, and this tree migrated it forward.
// N+1 boots over it and accepts the row of the edited version as it is, so N, and the release
// before this change, boot over it again. The control writes the row N+1's runner would have
// written had it moved the row to the file's own identity, the earlier design: N then refuses the
// row and exits 1, naming it, which is the boot this row exists to keep.
func TestTheReleaseBeforeBootsOverADatabaseTheNextReleaseBootedWithAReplacedFile(t *testing.T) {
	t.Parallel()
	b := newTwoBuilds(t)
	ctx := context.Background()
	next, files := nextRelease(t, editedMigration)
	edited, release := files[0].edited, files[0].release
	// recorded reads what version 1's row records: the identity N's runner records of its file, and
	// the text applied, which the lane's database records as a text N's file accepts, or as none
	// where this tree filled the row the previous build's runner wrote with no name.
	recorded := func() (name, checksum, applied string) {
		t.Helper()
		var text *string
		if err := b.database.Pool.QueryRow(ctx, "select name, checksum, applied_checksum from schema_migrations where version = 1").Scan(&name, &checksum, &text); err != nil {
			t.Fatalf("read the row of version 1: %v", err)
		}
		if text != nil {
			applied = *text
		}
		return name, checksum, applied
	}
	boot := func(binary twoBuildExecutable, which string) {
		t.Helper()
		p := binary.start(t, b.databaseURL(t), b.options(nil))
		waitTwoBuildHealthy(t, p)
		stop(t, p)
		t.Logf("%s booted and stopped", which)
	}
	name, checksum, applied := recorded()
	first := release.RecordedIdentity()
	if name != first.Name || checksum != first.Checksum || (applied != "" && !accepts(release, applied)) {
		t.Fatalf("version 1 records %s sha256:%s, applied %q, before N+1 boots; want %s, the identity N's runner records of its file, and a text N's file accepts, or none", name, checksum, applied, first)
	}
	boot(next, "release N+1, whose file declares N's identity,")
	if n, c, a := recorded(); n != name || c != checksum || a != applied {
		t.Errorf("after N+1 booted, version 1 records %s sha256:%s, applied %q; want the row left as it was", n, c, a)
	}
	boot(b.executable, "release N, this tree,")
	options := b.options(nil)
	options.WebDist = b.build.path("web")
	previous := b.build.executable().start(t, b.databaseURL(t), options)
	waitTwoBuildHealthy(t, previous)
	stop(t, previous)
	t.Logf("the %s booted and stopped", b.previousName())

	// Control: the row as the earlier design moved it.
	if _, err := b.database.Pool.Exec(ctx, "update schema_migrations set checksum = $1 where version = 1", pgmigrate.Checksum(edited)); err != nil {
		t.Fatalf("control: move the row to N+1's identity: %v", err)
	}
	refusedBoot(t, b, b.databaseURL(t), b.executable.path, "control: release N over the moved row",
		"migrations refused, none applied: version 1 is recorded as "+first.Name+" sha256:"+pgmigrate.Checksum(edited))
}

// Once this runner is the previous build, this lane boots it over a database a pull request's tree
// migrated. A pull request that edits a shipped migration in place, with the replaces line the
// pre-merge check requires, must keep the lane green. Here this tree, N, stands for that previous
// build, since its runner judges the applied text, and N+1 (nextRelease) for the pull request's
// tree, which edits 0001_init, #4466's migration and the three migrations whose statements an edit
// before the statement rule changed, each of which records a later text of its chain than its first
// (store's earlierTexts). N migrates the starting schema from empty and seeds through its API.
// N+1 migrates it forward, so the database records N's text of each edited version as applied,
// and N boots over it. A database N+1 migrated from empty records the earlier text N records
// (pgmigrate.Migration.AppliedChecksum), since N+1's edit changed comments alone. N boots over
// it too, as a rolling update and a rollback of a database the later release created
// need. The control writes, in each edited version's row, the edit's own text, as a runner before
// pgmigrate.EarlierTexts recorded it: N refuses that database and exits 1, naming each.
func TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration(t *testing.T) {
	t.Parallel()
	previous := openPreviousBuild(t)
	_, commit := twoBuildCurrentSource(t)
	var current twoBuildExecutable
	var pair *twoBuilds
	if previous.commit == commit {
		current = twoBuildCurrentBeside(t, previous)
	} else {
		// Let the ordinary lane finish before starting N's boot and N+1's migrate step on the
		// edited database, so they do not contend with both reference cold starts. The pair also
		// checks its own lane's order, the previous build's step first and this tree's migrate
		// step second (requireEarlierBuildFirst), and provides the NATS connection and boot
		// options.
		pair = newTwoBuildsOf(t, previous)
		current = pair.executable
	}
	ctx := context.Background()
	names := append([]string{editedMigration, attributionRule}, laterTextMigrations...)
	next, files := nextRelease(t, names...)

	var lane string
	if pair == nil {
		// The unstamped same-source control has no matching solo template.
		lane = storetest.Empty(t)
	} else {
		database := storetest.OpenBuilt(t, soloMigrationTemplate(t, current))
		lane = databaseURLOf(t, database)
		database.Pool.Close()
		if err := clearCopiedLaneSteps(ctx, lane, current.stamp); err != nil {
			t.Fatalf("prepare the copied database for the edited rollout: %v", err)
		}
	}
	migrateLaneDatabase(t, lane, current, next)
	// N's boot and N+1's migrate step have exited, and the fixture closes its own connections,
	// before this check. The grace preserves the clone's check for a future client that stays
	// connected.
	if err := storetest.WaitForNoClientSessions(t, lane); err != nil {
		t.Fatalf("check for client sessions on the edited rollout database: %v", err)
	}
	var options dispatchOptions
	if pair != nil {
		options = pair.options(nil)
	} else {
		_, nats := multiprocessNATS(t)
		options = dispatchOptions{NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey}
	}
	release := current.start(t, lane, options)
	waitTwoBuildHealthy(t, release)
	stop(t, release)
	t.Log("release N booted over the seeded database: N migrated its starting schema from empty and N+1 migrated it forward")

	embedded, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatalf("this tree's embedded set: %v", err)
	}
	recordsOf := map[string]string{}
	for _, m := range embedded {
		recordsOf[m.Name] = m.AppliedChecksum()
	}
	fresh := storetest.Empty(t)
	migrateInOrder(t, fresh, laneStep{next, "migrate"})
	conn, err := pgx.Connect(ctx, fresh)
	if err != nil {
		t.Fatalf("connect to the database N+1 migrated from empty: %v", err)
	}
	defer conn.Close(ctx)
	for _, file := range files {
		var applied string
		if err := conn.QueryRow(ctx, "select applied_checksum from schema_migrations where version = $1", file.release.Version).Scan(&applied); err != nil {
			t.Fatalf("read the row of %s: %v", file.release.Name, err)
		}
		if want := recordsOf[file.release.Name]; applied != want || want == pgmigrate.Checksum(file.edited) {
			t.Errorf("N+1 recorded %s as applied for %s; want %s, the text N records, not the edit's own %s", applied, file.release.Name, want, pgmigrate.Checksum(file.edited))
		}
	}
	release = current.start(t, fresh, options)
	waitTwoBuildHealthy(t, release)
	stop(t, release)
	t.Log("release N booted over a database N+1 migrated from empty")

	// Control: each edited version's row records the edit's own text, as runners recorded it before.
	for _, file := range files {
		if _, err := conn.Exec(ctx, "update schema_migrations set applied_checksum = $1 where version = $2", pgmigrate.Checksum(file.edited), file.release.Version); err != nil {
			t.Fatalf("control: record the edit's own text of %s: %v", file.release.Name, err)
		}
	}
	// One boot: its refusal names every refused version, so each file's line is read from it.
	options.Binary = current.path
	refused := startDispatchProcessWith(t, fresh, options)
	refused.WaitExit(t, "control: release N over rows that record N+1's own texts")
	if code := refused.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("control: release N exited %d over rows that record N+1's own texts; want 1, a refusal", code)
	}
	output := refused.Output.String()
	for _, file := range files {
		if want := appliedTextRefusal(file.release, pgmigrate.Checksum(file.edited)); !strings.Contains(output, want) {
			t.Errorf("control: release N's refusal does not say %q:\n%s", want, output)
		}
	}
}

// The seed counts display trees through their parent, not through tables retention can drop.
// Its required tables still have to grow, regardless of what happened to the display trees.
func TestLaneSeedCensusCountsLogicalTablesAcrossPartitionRetirement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("connect to the census fixture: %v", err)
	}
	defer conn.Close(context.Background())
	exec := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("census fixture %q: %v", sql, err)
		}
	}
	exec(`
		create table public.text_trees (version int) partition by range (version);
		create table public.text_trees_legacy partition of public.text_trees for values from (minvalue) to (11);
		create table public.text_trees_v11 partition of public.text_trees for values from (11) to (12);
		create table public.text_trees_v12 partition of public.text_trees for values from (12) to (13);
		create table public.text_trees_v11_cache (id int);
		insert into public.text_trees values (10), (11), (12), (12);
		insert into public.text_trees_v11_cache values (1);
	`)
	checkCensus := func(wantTrees int64) {
		t.Helper()
		want := map[string]int64{"text_trees": wantTrees, "text_trees_v11_cache": 1}
		if got := tableRowCounts(t, conn); !maps.Equal(got, want) {
			t.Fatalf("census = %v, want %v", got, want)
		}
	}
	checkCensus(4)
	exec(`alter table public.text_trees detach partition public.text_trees_legacy concurrently`)
	exec(`alter table public.text_trees detach partition public.text_trees_v11 concurrently`)
	checkCensus(2) // The retired tables still exist but are no longer part of the parent.
	exec(`drop table public.text_trees_legacy, public.text_trees_v11`)
	checkCensus(2)

	for _, seeded := range seededTables {
		exec("create table " + pgx.Identifier{"public", seeded.table}.Sanitize() + " (id int)")
	}
	exec(`insert into public.people values (1)`)
	before := tableRowCounts(t, conn)
	for _, seeded := range seededTables {
		if seeded.table != "people" && seeded.table != "events" {
			exec("insert into " + pgx.Identifier{"public", seeded.table}.Sanitize() + " values (1)")
		}
	}
	exec(`drop table public.events`)
	want := []string{
		"people (the test's person, whom the earlier build records at its first request (header identity))",
		"events (every write, the change of an issue's status (PATCH /api/v1/issues/{key}) among them)",
	}
	if got := seededTablesWithoutGrowth(before, tableRowCounts(t, conn)); !slices.Equal(got, want) {
		t.Fatalf("missing or unchanged required tables = %q, want %q", got, want)
	}
	exec(`insert into public.people values (2); create table public.events (id int); insert into public.events values (1)`)
	if got := seededTablesWithoutGrowth(before, tableRowCounts(t, conn)); len(got) > 0 {
		t.Fatalf("all required tables grew, but the seed would refuse %q", got)
	}
}
