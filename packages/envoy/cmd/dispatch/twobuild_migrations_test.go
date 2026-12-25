//go:build twobuild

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

const (
	editedMigration = "0001_init.up.sql"
	attributionRule = "20261105070440_pull_request_heads_attribution_rule.up.sql"
)

var laterTextMigrations = []string{
	"20261202072449_search_text_versions_spec.up.sql",
	"20261203165018_question_map_revisions.up.sql",
	"20261205112557_reference_excerpt_owed.up.sql",
}

type editedFile struct {
	release pgmigrate.Migration
	edited  []byte
}

const nextReleaseVariable = "DISPATCH_NEXT_RELEASE_BUILDS"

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

func accepts(m pgmigrate.Migration, checksum string) bool {
	return checksum == m.Checksum || slices.ContainsFunc(m.Replaces, func(replaced pgmigrate.Identity) bool { return replaced.Checksum == checksum })
}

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

func TestTheReleaseBeforeBootsOverADatabaseTheNextReleaseBootedWithAReplacedFile(t *testing.T) {
	t.Parallel()
	b := newTwoBuilds(t)
	ctx := context.Background()
	next, files := nextRelease(t, editedMigration)
	edited, release := files[0].edited, files[0].release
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

	if _, err := b.database.Pool.Exec(ctx, "update schema_migrations set checksum = $1 where version = 1", pgmigrate.Checksum(edited)); err != nil {
		t.Fatalf("control: move the row to N+1's identity: %v", err)
	}
	refusedBoot(t, b, b.databaseURL(t), b.executable.path, "control: release N over the moved row",
		"migrations refused, none applied: version 1 is recorded as "+first.Name+" sha256:"+pgmigrate.Checksum(edited))
}

func TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration(t *testing.T) {
	t.Parallel()
	diagnostic9444TestPhase(t, "case begin")
	defer diagnostic9444TestPhase(t, "case ended")
	previous := openPreviousBuild(t)
	_, commit := twoBuildCurrentSource(t)
	var current twoBuildExecutable
	var pair *twoBuilds
	if previous.commit == commit {
		current = twoBuildCurrentBeside(t, previous)
	} else {
		pair = newTwoBuildsOf(t, previous)
		current = pair.executable
	}
	ctx := context.Background()
	names := append([]string{editedMigration, attributionRule}, laterTextMigrations...)
	next, files := nextRelease(t, names...)
	diagnostic9444TestPhase(t, "same-source pair and next-release overlay resolved")

	var lane string
	if pair == nil {
		lane = storetest.Empty(t)
	} else {
		database := storetest.OpenBuilt(t, soloMigrationTemplate(t, current))
		lane = databaseURLOf(t, database)
		database.Pool.Close()
		if err := clearCopiedLaneSteps(ctx, lane, current.stamp); err != nil {
			t.Fatalf("prepare the copied database for the edited rollout: %v", err)
		}
	}
	diagnostic9444TestPhase(t, "lane database ready; begin lane boot and migration")
	migrateLaneDatabase(t, lane, current, next)
	diagnostic9444TestPhase(t, "lane boot and migration ended")
	diagnostic9444TestPhase(t, "WaitForNoClientSessions before")
	if err := storetest.WaitForNoClientSessions(t, lane); err != nil {
		t.Fatalf("check for client sessions on the edited rollout database: %v", err)
	}
	diagnostic9444TestPhase(t, "WaitForNoClientSessions after")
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
	diagnostic9444TestPhase(t, "release N healthy over seeded database and stopped")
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
	diagnostic9444TestPhase(t, "fresh database ready; begin next-release migration from empty")
	migrateInOrder(t, fresh, laneStep{next, "migrate"})
	diagnostic9444TestPhase(t, "next-release migration from empty ended")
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
	diagnostic9444TestPhase(t, "migration checksum assertions ended")
	release = current.start(t, fresh, options)
	waitTwoBuildHealthy(t, release)
	stop(t, release)
	diagnostic9444TestPhase(t, "release N healthy over next-release fresh database and stopped")
	t.Log("release N booted over a database N+1 migrated from empty")

	for _, file := range files {
		if _, err := conn.Exec(ctx, "update schema_migrations set applied_checksum = $1 where version = $2", pgmigrate.Checksum(file.edited), file.release.Version); err != nil {
			t.Fatalf("control: record the edit's own text of %s: %v", file.release.Name, err)
		}
	}
	diagnostic9444TestPhase(t, "begin unchanged wrong-checksum refusal control")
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
	diagnostic9444TestPhase(t, "wrong-checksum refusal assertions ended")
}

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
	checkCensus(2)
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
