package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testrollback"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/waysback"
)

// runnerRevision stands for the commit of the target release in a manifest the tests write.
const runnerRevision = "0123456789abcdef0123456789abcdef01234567"

// runnerKinds are the outbox kinds of the target releases the tests write.
var runnerKinds = []string{"controller_notice", "notice", "state_boot", "state_change", "step_record", "supervise"}

// plantedVersion is above every migration of the release: the tests plant their own migrations there.
const plantedVersion = 29990101000000

func runnerVersions(t *testing.T, keep func(int) bool) []int {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var versions []int
	for _, migration := range all {
		if keep(migration.Version) {
			versions = append(versions, migration.Version)
		}
	}
	return versions
}

func runnerManifest(versions []int, applies ...string) waysback.Manifest {
	m := waysback.Manifest{Format: waysback.ManifestFormat, Revision: runnerRevision, Migrations: versions, OutboxKinds: runnerKinds}
	for _, feature := range waysback.Features {
		m.Procedures = append(m.Procedures, waysback.ProcedureAnswer{File: feature.File, Feature: feature.Commit, Applies: slices.Contains(applies, feature.File)})
	}
	return m
}

func everyVersion(int) bool { return true }

// runnerStore is a migrated store for a test of the runner. The runner refuses a store that records
// a migration its release lacks: a newer release ran there (selectSteps). In the daemon rollback
// replay every template records the candidate's migrations, so the store first takes the candidate's
// ways back through testrollback.Newer, as an operator runs a newer release's ways back with that
// release's image before this release's runner; outside the replay Newer runs nothing, and the store
// opens no session for it. Where the store then still records a migration of the newer release that
// carries no way back, or whose way back keeps its row, the replay skips the test in Newer: no
// operator can take that store back to this release. Any other migration that a newer release keeps
// recorded stops the test here, where the runner would refuse the store.
func runnerStore(t *testing.T) *Store {
	t.Helper()
	st := migratedStore(t)
	var conn *wayBackConn
	testrollback.Newer(t, []string{testProject}, func(block string) error {
		if conn == nil {
			conn = openWayBackConn(t, st)
		}
		_, err := conn.run(t, block, "")
		return err
	})
	if conn != nil {
		if err := conn.conn.Close(t.Context()); err != nil {
			t.Fatalf("close the session of the newer release's ways back: %v", err)
		}
	}
	if newer := rowsAsText(t, st, `select version::text from schema_version where version <> all($1::bigint[]) order by version`,
		runnerVersions(t, everyVersion)); len(newer) > 0 {
		t.Fatalf("the store records %s, which this release lacks, after the newer release's ways back: this release's runner refuses such a store", strings.Join(newer, ", "))
	}
	return st
}

func runTheRunner(t *testing.T, st *Store, o waysback.Options) (waysback.Result, string) {
	t.Helper()
	return runTheRunnerWithin(t.Context(), t, st, o)
}

// runTheRunnerWithin runs the runner under ctx, which can end a run that waits on a lock.
func runTheRunnerWithin(ctx context.Context, t *testing.T, st *Store, o waysback.Options) (waysback.Result, string) {
	t.Helper()
	var out bytes.Buffer
	if o.DSN == "" {
		o.DSN = st.Pool().Config().ConnString()
	}
	o.Out = &out
	if o.SQLFiles == nil {
		o.SQLFiles = SQLFiles()
	}
	result := waysback.Run(ctx, o)
	t.Logf("the runner (plan %t) exited %d and printed:\n%s", o.Plan, result.Code, out.String())
	return result, out.String()
}

// sideSession is a session of its own on st's database, named application.
func sideSession(t *testing.T, st *Store, application string) *pgx.Conn {
	t.Helper()
	config := st.Pool().Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = application
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func selectedNames(result waysback.Result) []string {
	names := make([]string, len(result.Selected))
	for i, s := range result.Selected {
		names[i] = strings.TrimSuffix(s.Name, ".up.sql")
	}
	return names
}

// namesAbove names the store's migrations above version, newest first, as selectedNames names
// them. Above claimsBootRelaunchOwedVersion, the newest migration of this release, they are the
// migrations that main adds later, and a run takes them back before this release's.
func namesAbove(t *testing.T, version int) []string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, migration := range slices.Backward(all) {
		if migration.Version <= version {
			break
		}
		names = append(names, strings.TrimSuffix(migration.Name, ".up.sql"))
	}
	return names
}

// noWayBackAbove lists, oldest first, the versions of the store's migrations above version whose
// header says they carry no way back, which a run leaves recorded. Above
// claimsBootRelaunchOwedVersion they are main's later migrations, such as 20270101205600.
func noWayBackAbove(t *testing.T, version int) []int {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var versions []int
	for _, migration := range all {
		if migration.Version <= version {
			continue
		}
		if _, err := migrations.WayBack(migration.Version); errors.Is(err, migrations.ErrNoWayBack) {
			versions = append(versions, migration.Version)
		}
	}
	return versions
}

func plantedMigration(version int, slug string, header ...string) migrations.Migration {
	lines := []string{fmt.Sprintf("-- %d_%s.up.sql — a migration the runner's tests plant.", version, slug), "--"}
	for _, line := range header {
		lines = append(lines, strings.TrimRight("-- "+line, " "))
	}
	return migrations.Migration{Version: version, Name: fmt.Sprintf("%d_%s.up.sql", version, slug), SQL: strings.Join(lines, "\n") + "\n"}
}

// plantWithTable is a migration that makes table, holding rows, and whose way back first runs before.
func plantWithTable(version int, slug, table string, rows int, before ...string) migrations.Migration {
	header := append([]string{"begin;"}, before...)
	header = append(header, "drop table "+table+";", fmt.Sprintf("delete from schema_version where version = %d;", version), "commit;")
	m := plantedMigration(version, slug, header...)
	m.SQL += fmt.Sprintf("create table %s (id int primary key);\ninsert into %s select generate_series(1, %d);\n", table, table, rows)
	return m
}

func plantMigrations(t *testing.T, st *Store, planted ...migrations.Migration) []migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	set := append(slices.Clone(all), planted...)
	if applied, err := st.pool.pg.Migrate(t.Context(), set); err != nil || applied != len(planted) {
		t.Fatalf("apply the planted migrations: applied %d of %d, %v", applied, len(planted), err)
	}
	return set
}

func TestTheRunnerTakesAStoreBackToTheTargetsMigrations(t *testing.T) {
	t.Parallel()
	const target = 20261228153533
	ctx := t.Context()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate to head: %v", err)
	}
	head := databaseState(t, st)

	want := emptyStore(t)
	migrateThrough(t, want, target)
	applyNoWayBackAbove(t, want, target, 0)
	applyVersion(t, want, quietTreeNoticeRecoveryVersion)

	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, func(v int) bool { return v <= target }))})
	if result.Code != waysback.ExitDone {
		t.Fatalf("the runner exited %d, want 0:\n%s", result.Code, out)
	}
	// Main's migrations above this release come off first. Store.Migrate records 20261229215009
	// together with 20261228153529, so it comes off last.
	if got, want := selectedNames(result), append(namesAbove(t, claimsBootRelaunchOwedVersion),
		"20261230195906_claims_boot_relaunch_owed", "20261230032324_taskway_runs_and_turn_ends", "20261229143831_kept_forgotten",
		"20261229130633_dispatch_recovery_generations", "20261229083200_selected_claim_states", "20261229081038_admission_blockers",
		"20261228174929_open_check_claims_over", "20261229215009_recover_quiet_tree_notices",
	); !slices.Equal(got, want) {
		t.Fatalf("the runner took back %q, want %q: newest first by what the store recorded", got, want)
	}
	// 20261229215009's way back keeps its row; the others carry no way back.
	wantKept := append([]int{20261229081038, quietTreeNoticeRecoveryVersion}, noWayBackAbove(t, claimsBootRelaunchOwedVersion)...)
	if got, want := slices.Sorted(slices.Values(result.Kept)), slices.Sorted(slices.Values(wantKept)); !slices.Equal(got, want) {
		t.Errorf("the runner reports %v as staying recorded, want %v", got, want)
	}
	if extra, missing := shapeDiff(databaseState(t, st), databaseState(t, want)); len(extra)+len(missing) > 0 {
		t.Fatalf("after the run the store is not the target's with what stays recorded: extra %q; missing %q", extra, missing)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if extra, missing := shapeDiff(databaseState(t, st), head); len(extra)+len(missing) > 0 {
		t.Fatalf("the roll forward does not bring the store back to head: extra %q; missing %q", extra, missing)
	}
}

// claimsBootRelaunchOwedVersion is the migration whose header says to run its way back before an
// older daemon starts. Its way back is a comment block inside its up file, not a file of its own.
const claimsBootRelaunchOwedVersion = 20261230195906

func TestTheRunnerRunsTheWayBackInTheHeaderOfClaimsBootRelaunchOwed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == claimsBootRelaunchOwedVersion })
	if i < 0 {
		t.Fatalf("UNKNOWN: this release holds no migration %d", claimsBootRelaunchOwedVersion)
	}
	st := runnerStore(t)
	hasColumn := func() bool {
		t.Helper()
		var has bool
		if err := st.Pool().QueryRow(ctx, `select exists (select 1 from pg_attribute where attrelid = 'claims'::regclass
			and attname = 'boot_relaunch_owed' and not attisdropped)`).Scan(&has); err != nil {
			t.Fatal(err)
		}
		return has
	}
	if !hasColumn() {
		t.Fatal("UNKNOWN: the migrated store has no claims.boot_relaunch_owed, so the test cannot see the way back run")
	}
	head := databaseState(t, st)

	// The target holds every migration but this one, so the runner selects it alone.
	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, func(v int) bool { return v != claimsBootRelaunchOwedVersion }))})
	if result.Code != waysback.ExitDone {
		t.Fatalf("the runner exited %d, want 0:\n%s", result.Code, out)
	}
	if got, want := result.Selected, []waysback.Selected{{Version: claimsBootRelaunchOwedVersion, Name: all[i].Name, WayBack: true}}; !slices.Equal(got, want) {
		t.Fatalf("the runner selected %+v, want %+v: the migration with the way back in its header", got, want)
	}
	if hasColumn() {
		t.Errorf("claims.boot_relaunch_owed is still there after the run: the runner did not run the way back in the header of %s", all[i].Name)
	}
	if got := rowsAsText(t, st, `select version::text from schema_version where version = $1`, claimsBootRelaunchOwedVersion); len(got) != 0 {
		t.Errorf("schema_version still records %d after the run", claimsBootRelaunchOwedVersion)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if extra, missing := shapeDiff(databaseState(t, st), head); len(extra)+len(missing) > 0 {
		t.Fatalf("the roll forward does not bring the store back to head: extra %q; missing %q", extra, missing)
	}
}

func TestTheRunnerRefusesTheWaysBackToLegionV30470AndChangesNothing(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile("testdata/ways-back/legion-v30.47.0.json")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := waysback.ReadManifest(bytes.NewReader(text))
	if err != nil {
		t.Fatalf("read legion-v30.47.0's manifest: %v", err)
	}
	st := runnerStore(t)
	before := databaseState(t, st)
	held := runnerVersions(t, func(v int) bool { return !slices.Contains(manifest.Migrations, v) })
	for _, plan := range []bool{true, false} {
		result, out := runTheRunner(t, st, waysback.Options{Manifest: manifest, Plan: plan})
		if result.Code != waysback.ExitRefused {
			t.Fatalf("plan %t: the runner exited %d, want 3", plan, result.Code)
		}
		var got []int
		for _, s := range result.Selected {
			got = append(got, s.Version)
		}
		if !slices.Equal(slices.Sorted(slices.Values(got)), held) {
			t.Fatalf("plan %t: the runner selected %d versions, want the %d head holds and legion-v30.47.0 lacks", plan, len(got), len(held))
		}
		for _, late := range []int{20261212082621, 20261221094715, 20261221102339, 20261221115720} {
			if !slices.Contains(got, late) {
				t.Errorf("plan %t: the runner did not select %d, which landed below legion-v30.47.0's newest migration and is not in it", plan, late)
			}
		}
		if !strings.Contains(out, "20261221215139_step_pull_request") || !strings.Contains(out, "<PROJECT>") {
			t.Errorf("plan %t: the runner did not refuse 20261221215139_step_pull_request for its <PROJECT>", plan)
		}
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
	}
}

func TestTheRunnerRefusesAMigrationThatAsksForARestoreBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, header string
		says         []string
	}{
		{"a header that asks for a restore", "It carries no way back: a rollback past it needs the database restored from a backup taken before it applied.",
			[]string{"restored from a backup", "NoWayBack"}},
		// The runner does not read this as a restore: the table classifies each migration instead.
		{"a header that asks for a snapshot in other words", "Recover the store from the pre-upgrade snapshot. It carries no way back.", []string{"NoWayBack"}},
		{"a header that says nothing of a restore", "It carries no way back.", []string{"NoWayBack"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := runnerStore(t)
			restore := plantedMigration(plantedVersion+1, "restore_only", tc.header)
			restore.SQL += "create table runner_restore (id int);\n"
			newer := plantWithTable(plantedVersion+2, "newer_table", "runner_newer", 3)
			set := plantMigrations(t, st, restore, newer)
			before := databaseState(t, st)
			result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
			if result.Code != waysback.ExitRefused || !strings.Contains(out, strings.TrimSuffix(restore.Name, ".up.sql")) {
				t.Fatalf("the runner exited %d, want 3 and a refusal that names %s", result.Code, restore.Name)
			}
			for _, say := range tc.says {
				if !strings.Contains(out, say) {
					t.Errorf("the refusal does not say %q", say)
				}
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("the runner changed the store before it refused: extra %q; missing %q", extra, missing)
			}
		})
	}
}

func TestTheRunnerUndoesTheWholeGroupWhenAWayBackRefuses(t *testing.T) {
	t.Parallel()
	st := runnerStore(t)
	oldest := plantWithTable(plantedVersion+1, "oldest", "runner_oldest", 1, "do $$ begin raise exception 'P1 ran'; end $$;")
	refusing := plantWithTable(plantedVersion+2, "refusing", "runner_refusing", 1,
		"do $$ begin raise exception using errcode = 'LGW99', message = 'P2 refuses: a row of runner_refusing is still there'; end $$;")
	newest := plantWithTable(plantedVersion+3, "newest", "runner_newest", 4)
	set := plantMigrations(t, st, oldest, refusing, newest)
	before := databaseState(t, st)
	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
	if result.Code != waysback.ExitRefused {
		t.Fatalf("the runner exited %d, want 3", result.Code)
	}
	if !strings.Contains(out, strings.TrimSuffix(refusing.Name, ".up.sql")) || !strings.Contains(out, "LGW99") || !strings.Contains(out, "P2 refuses") {
		t.Errorf("the output does not name %s, its SQLSTATE LGW99 and its message", refusing.Name)
	}
	if strings.Contains(out, "P1 ran") {
		t.Errorf("the way back of %s, older than the one that refused, ran", oldest.Name)
	}
	if got := rowsAsText(t, st, `select count(*)::text from runner_newest`); !slices.Equal(got, []string{"4"}) {
		t.Errorf("runner_newest holds %v rows after the refusal, want its 4", got)
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("a refusal kept a change of the group: extra %q; missing %q", extra, missing)
	}
}

func TestTheRunnerRefusesWhileADaemonHoldsAProjectOfTheDatabase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := runnerStore(t)
	manifest := runnerManifest(runnerVersions(t, func(v int) bool { return v != 20261230032324 }))
	hold, err := st.TakeProject(ctx, "OTHER", ProjectLockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	result, out := runTheRunner(t, st, waysback.Options{Manifest: manifest})
	if result.Code != waysback.ExitRefused || !strings.Contains(out, "OTHER") {
		t.Fatalf("the runner exited %d while project OTHER's daemon runs, want 3 and a refusal naming OTHER", result.Code)
	}
	plan, out := runTheRunner(t, st, waysback.Options{Manifest: manifest, Plan: true})
	if plan.Code != waysback.ExitRefused || len(plan.Daemons) != 1 || !strings.Contains(plan.Daemons[0], "OTHER") || !strings.Contains(out, "OTHER") {
		t.Fatalf("plan mode exited %d and found daemons %q, want 3, as the run refuses, and the daemon of OTHER", plan.Code, plan.Daemons)
	}
	if !slices.Contains(rowsAsText(t, st, `select version::text from schema_version`), "20261230032324") {
		t.Fatal("a refused run took 20261230032324 back")
	}
	if err := hold.Release(ctx); err != nil {
		t.Fatal(err)
	}
	holdsGone(t, st)
	if result, _ := runTheRunner(t, st, waysback.Options{Manifest: manifest}); result.Code != waysback.ExitDone {
		t.Fatalf("the runner exited %d once OTHER's daemon stopped, want 0", result.Code)
	}

	recordtest.Seed(t, st.Pool(), record.Issue{Key: "LEGION-1", Project: "LEGION", Tree: "LEGION-1", Repo: "acme/widgets", GitHubRepo: "acme/widgets",
		DefaultBranch: "main", Title: "rolls back", Generation: 1, Status: "todo"}, phase.Admitted)
	config := st.Pool().Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = "psql"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(hashtextextended('legion.daemon:LEGION', 0))`); err != nil {
		t.Fatal(err)
	}
	all := runnerManifest(runnerVersions(t, func(v int) bool { return v != 20261229083200 }))
	if result, out := runTheRunner(t, st, waysback.Options{Manifest: all}); result.Code != waysback.ExitRefused || !strings.Contains(out, "LEGION") || !strings.Contains(out, "psql") {
		t.Fatalf("the runner exited %d while a psql session holds project LEGION, want 3 and a refusal naming LEGION and psql", result.Code)
	}
}

const readmittedApprovalStepKeyVersion = 20261230125723

// readmittedApprovalStepKey is the migration of cybermonklabs/legion#16711, embedded where it has
// landed, else its copy at a17a348704d6f2ec4635604494f4dd4a1d4fc998.
func readmittedApprovalStepKey(t *testing.T) []migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(all, func(m migrations.Migration) bool { return m.Version == readmittedApprovalStepKeyVersion }) {
		return all
	}
	const name = "20261230125723_readmitted_approval_step_key.up.sql"
	text, err := os.ReadFile("testdata/ways-back/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return append(all, migrations.Migration{Version: readmittedApprovalStepKeyVersion, Name: name, SQL: string(text)})
}

func TestTheRunnerRefusesTheKeptForgottenWayBackAfterTheStepKeyWayBackAndChangesNothing(t *testing.T) {
	t.Parallel()
	for _, owed := range []bool{true, false} {
		t.Run("owed both "+strconv.FormatBool(owed), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := runnerStore(t)
			set := readmittedApprovalStepKey(t)
			if _, err := st.pool.pg.Migrate(ctx, set); err != nil {
				t.Fatal(err)
			}
			recordtest.Seed(t, st.Pool(), record.Issue{Key: "LEGION-1", Project: "LEGION", Tree: "LEGION-1", Repo: "acme/widgets", GitHubRepo: "acme/widgets",
				DefaultBranch: "main", Title: "a root", Generation: 1, Status: "in_progress"}, phase.Admitted)
			if owed {
				execAll(t, st, `insert into processed_events (source, event_id) values
					('kept-approval-owed', 'LEGION-1 criteria 1'), ('kept-approval-owed', 'LEGION-1 spec 1')`)
			}
			var boots int
			if err := st.Pool().QueryRow(ctx, `select count(*) from daemon_boot`).Scan(&boots); err != nil {
				t.Fatal(err)
			}
			// The newest migration of the store before the run: this release's, or a newer one that
			// main adds. A refused run leaves it as it was.
			newer, err := st.SchemaVersion(ctx)
			if err != nil {
				t.Fatal(err)
			}
			before := databaseState(t, st)
			result, out := runTheRunner(t, st, waysback.Options{
				Manifest:   runnerManifest(runnerVersions(t, func(v int) bool { return v < 20261229143831 })),
				Migrations: set,
			})
			if !owed {
				if result.Code != waysback.ExitDone {
					t.Fatalf("with no approval owed twice the runner exited %d, want 0", result.Code)
				}
				if got := rowsAsText(t, st, `select pg_get_constraintdef(oid) from pg_constraint where conname = 'readmitted_approvals_pkey'`); !slices.Equal(got, []string{"PRIMARY KEY (issue)"}) {
					t.Errorf("readmitted_approvals_pkey is %q after the run, want the release before's PRIMARY KEY (issue)", got)
				}
				// 20261229215009's way back keeps its row, and main's later migrations that carry no
				// way back stay recorded.
				want := []string{strconv.Itoa(quietTreeNoticeRecoveryVersion)}
				for _, version := range noWayBackAbove(t, claimsBootRelaunchOwedVersion) {
					want = append(want, strconv.Itoa(version))
				}
				if got := rowsAsText(t, st, `select version::text from schema_version where version >= 20261229143831 order by 1`); !slices.Equal(got, want) {
					t.Errorf("after the run schema_version holds %q above the target, want %q", got, want)
				}
				return
			}
			if result.Code != waysback.ExitRefused {
				t.Fatalf("the runner exited %d, want 3", result.Code)
			}
			// The planted step key migration is recorded last, so it comes off first; main's
			// migrations above this release follow it.
			want := append([]string{"20261230125723_readmitted_approval_step_key"}, namesAbove(t, claimsBootRelaunchOwedVersion)...)
			want = append(want, "20261230195906_claims_boot_relaunch_owed", "20261230032324_taskway_runs_and_turn_ends",
				"20261229143831_kept_forgotten", "20261229215009_recover_quiet_tree_notices")
			if got := selectedNames(result); !slices.Equal(got, want) {
				t.Errorf("the runner selected %q, want %q", got, want)
			}
			for _, says := range []string{"20261229143831_kept_forgotten", "owed the approval of both steps", "P0001"} {
				if !strings.Contains(out, says) {
					t.Errorf("the refusal does not say %q", says)
				}
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("the refusal kept a change of the group: extra %q; missing %q", extra, missing)
			}
			if got := rowsAsText(t, st, `select application_name from pg_stat_activity where datname = current_database() and application_name like 'legion % boot %'`); len(got) != 0 {
				t.Errorf("after the refusal sessions hold a project's name: %q", got)
			}
			var after int
			if err := st.Pool().QueryRow(ctx, `select count(*) from daemon_boot`).Scan(&after); err != nil || after != boots {
				t.Errorf("daemon_boot holds %d rows after the run (%v), want the %d before it", after, err, boots)
			}
			again, err := Open(ctx, st.Pool().Config().ConnString())
			if err != nil {
				t.Fatalf("open the store again after the refusal: %v", err)
			}
			defer again.Close()
			if version, err := again.SchemaVersion(ctx); err != nil || version != newer {
				t.Fatalf("the newer release reads schema version %d (%v) after the refusal, want the %d it read before the run", version, err, newer)
			}
		})
	}
}

func queueOutbox(t *testing.T, st *Store, kind, issue, payload string) int64 {
	t.Helper()
	var id int64
	if err := st.Pool().QueryRow(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, now() + interval '1 hour', '') returning id`, kind, issue, payload).Scan(&id); err != nil {
		t.Fatalf("queue a %s row of %s: %v", kind, issue, err)
	}
	return id
}

func queued(t *testing.T, st *Store, id int64) bool {
	t.Helper()
	return slices.Equal(rowsAsText(t, st, `select 'queued' from outbox where id = `+strconv.FormatInt(id, 10)), []string{"queued"})
}

const generationOnly = `{"project":"%s","run":"74454551-20e9-4529-8d0b-2c63459e3788","changes":[{"field":"generation","old":1,"new":2}]}`

func TestTheRunnerRunsEachProcedureWhoseFeatureTheTargetLacks(t *testing.T) {
	t.Parallel()
	head := func(t *testing.T) []int { return runnerVersions(t, everyVersion) }
	belowTaskway := func(t *testing.T) []int { return runnerVersions(t, func(v int) bool { return v != 20261230032324 }) }

	t.Run("for every project where a way back runs", func(t *testing.T) {
		t.Parallel()
		st := runnerStore(t)
		legion := queueOutbox(t, st, "state_change", "LEGION", fmt.Sprintf(generationOnly, "LEGION"))
		acme := queueOutbox(t, st, "state_change", "ACME", fmt.Sprintf(generationOnly, "ACME"))
		result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t), "generation_way_back.sql")})
		if result.Code != waysback.ExitDone {
			t.Fatalf("the runner exited %d, want 0", result.Code)
		}
		if queued(t, st, legion) || queued(t, st, acme) {
			t.Errorf("a generation-only state change is still queued: LEGION %t, ACME %t", queued(t, st, legion), queued(t, st, acme))
		}
		i := slices.IndexFunc(result.Procedures, func(p waysback.ProcedureRun) bool { return p.File == "generation_way_back.sql" })
		if i < 0 || !slices.Contains(result.Procedures[i].Projects, "LEGION") || !slices.Contains(result.Procedures[i].Projects, "ACME") {
			t.Fatalf("the runner reports the procedures %+v, want generation_way_back.sql for LEGION and ACME", result.Procedures)
		}
		if !strings.Contains(out, "2f32bb827b3b2fb5e24eedeca618163c37b103e3") {
			t.Errorf("the output does not name generation_way_back.sql's feature commit")
		}
	})

	t.Run("for the named project where no way back runs", func(t *testing.T) {
		t.Parallel()
		st := runnerStore(t)
		legion := queueOutbox(t, st, "state_change", "LEGION", fmt.Sprintf(generationOnly, "LEGION"))
		acme := queueOutbox(t, st, "state_change", "ACME", fmt.Sprintf(generationOnly, "ACME"))
		manifest := runnerManifest(head(t), "generation_way_back.sql")
		if result, out := runTheRunner(t, st, waysback.Options{Manifest: manifest}); result.Code != waysback.ExitRefused || !strings.Contains(out, "--project") {
			t.Fatalf("with no way back to run and no --project the runner exited %d, want 3 and a refusal that asks for --project", result.Code)
		}
		if !queued(t, st, legion) || !queued(t, st, acme) {
			t.Fatal("a refused run deleted a queued state change")
		}
		if result, _ := runTheRunner(t, st, waysback.Options{Manifest: manifest, Projects: []string{"LEGION"}}); result.Code != waysback.ExitDone {
			t.Fatalf("with --project LEGION the runner exited %d, want 0", result.Code)
		}
		if queued(t, st, legion) || !queued(t, st, acme) {
			t.Errorf("after a run for LEGION alone: LEGION's row queued %t, want false; ACME's queued %t, want true", queued(t, st, legion), queued(t, st, acme))
		}
	})

	t.Run("only where the target lacks the feature", func(t *testing.T) {
		t.Parallel()
		st := runnerStore(t)
		// A target before 14bf4b8d moved deployment_roles_way_back.sql into the store lacks the file
		// and holds the deployment roles it takes back.
		held := queueOutbox(t, st, "controller_notice", "LEGION-1", `{"kind":"pod-wait-held","issue":"LEGION-1"}`)
		if result, _ := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(head(t)), Projects: []string{"LEGION"}}); result.Code != waysback.ExitDone || len(result.Procedures) != 0 {
			t.Fatalf("for a target that holds the deployment roles the runner exited %d and ran %+v, want 0 and no procedure", result.Code, result.Procedures)
		}
		if !queued(t, st, held) {
			t.Fatal("a procedure whose feature the target holds deleted a pod-wait-held notice")
		}
		if result, _ := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(head(t), "deployment_roles_way_back.sql"), Projects: []string{"LEGION"}}); result.Code != waysback.ExitDone {
			t.Fatalf("for a target before the deployment roles the runner exited %d, want 0", result.Code)
		}
		if queued(t, st, held) {
			t.Fatal("for a target before the deployment roles the pod-wait-held notice is still queued")
		}
	})

	t.Run("check_look once", func(t *testing.T) {
		t.Parallel()
		st := runnerStore(t)
		for _, fixture := range []struct {
			key   string
			phase phase.Phase
		}{{"LEGION-208", phase.Testing}, {"LEGION-209", phase.Done}, {"OTHER-208", phase.Testing}} {
			project, _, _ := strings.Cut(fixture.key, "-")
			recordtest.Seed(t, st.Pool(), record.Issue{Key: fixture.key, Project: project, Tree: fixture.key, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
				DefaultBranch: "main", Title: "check", Generation: 1, Status: "in_progress"}, fixture.phase)
			c := tmuxClaim(claim.Token("claim-" + fixture.key))
			c.Issue, c.Tree, c.Project = fixture.key, fixture.key, project
			c.ServingCheckLook = supervise.CheckLook{Look: 2, OpenedAt: time.Date(2026, 10, 19, 6, 0, 0, 0, time.UTC)}
			if _, err := st.PutClaim(t.Context(), c); err != nil {
				t.Fatal(err)
			}
		}
		result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(head(t), "check_look_way_back.sql"), Projects: []string{"LEGION"}})
		if result.Code != waysback.ExitDone {
			t.Fatalf("the runner exited %d, want 0", result.Code)
		}
		if runs := strings.Count(out, "ran check_look_way_back.sql for "); runs != 1 || !strings.Contains(out, "ran check_look_way_back.sql for LEGION\n") {
			t.Fatalf("the runner ran check_look_way_back.sql %d times, want once, for LEGION", runs)
		}
		if got, want := rowsAsText(t, st, `select issue || ' ' || serving_check_look || ' ' || (serving_check_opened_at is null) from claims order by issue`),
			[]string{"LEGION-208 0 true", "LEGION-209 2 false", "OTHER-208 2 false"}; !slices.Equal(got, want) {
			t.Fatalf("after one run the claims read %q, want %q", got, want)
		}
	})

	t.Run("undone by a later refusal", func(t *testing.T) {
		t.Parallel()
		st := runnerStore(t)
		legion := queueOutbox(t, st, "state_change", "LEGION", fmt.Sprintf(generationOnly, "LEGION"))
		set := plantMigrations(t, st, plantWithTable(plantedVersion+1, "refusing", "runner_refusing", 1,
			"do $$ begin raise exception using errcode = 'LGW99', message = 'refuses after the procedures'; end $$;"))
		result, _ := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(head(t), "generation_way_back.sql"), Migrations: set})
		if result.Code != waysback.ExitRefused {
			t.Fatalf("the runner exited %d, want 3", result.Code)
		}
		if !queued(t, st, legion) {
			t.Fatal("the generation procedure's delete stayed after a later way back refused")
		}
	})

	t.Run("refused where the rules do not cover a file", func(t *testing.T) {
		t.Parallel()
		st := runnerStore(t)
		before := databaseState(t, st)
		missing := runnerManifest(head(t))
		missing.Procedures = slices.DeleteFunc(slices.Clone(missing.Procedures), func(p waysback.ProcedureAnswer) bool { return p.File == "todo_wake_way_back.sql" })
		moved := runnerManifest(head(t))
		for i := range moved.Procedures {
			if moved.Procedures[i].File == "generation_way_back.sql" {
				moved.Procedures[i].Feature = strings.Repeat("1", 40)
			}
		}
		extra := SQLFiles()
		extra["new_field_way_back.sql"] = "update outbox set payload = payload - 'new' where project = '<PROJECT>';\n"
		other := SQLFiles()
		other["notes.sql"] = "select 1;\n"
		for _, tc := range []struct {
			name     string
			options  waysback.Options
			refusing string
		}{
			{"a manifest with no answer for a procedure", waysback.Options{Manifest: missing, Projects: []string{"LEGION"}}, "todo_wake_way_back.sql"},
			{"a manifest of another feature commit", waysback.Options{Manifest: moved, Projects: []string{"LEGION"}}, "generation_way_back.sql"},
			{"a procedure with no entry of the table", waysback.Options{Manifest: runnerManifest(head(t)), SQLFiles: extra, Projects: []string{"LEGION"}}, "new_field_way_back.sql"},
			{"another SQL file with no rule", waysback.Options{Manifest: runnerManifest(head(t)), SQLFiles: other, Projects: []string{"LEGION"}}, "notes.sql"},
		} {
			if result, out := runTheRunner(t, st, tc.options); result.Code != waysback.ExitRefused || !strings.Contains(out, tc.refusing) {
				t.Errorf("%s: the runner exited %d, want 3 and a refusal naming %s", tc.name, result.Code, tc.refusing)
			}
		}
		if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
			t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
		}
	})
}

func belowTaskway(t *testing.T) []int {
	return runnerVersions(t, func(v int) bool { return v != 20261230032324 })
}

// holdsGone waits until no session on st's database is named as a daemon's hold: a released hold's
// server session can stay in pg_stat_activity for a moment after its client closed it.
func holdsGone(t *testing.T, st *Store) {
	t.Helper()
	testwait.Until(t, "the released hold's session to end", func() (bool, bool) {
		left := rowsAsText(t, st, `select application_name from pg_stat_activity where datname = current_database() and application_name like 'legion % boot %'`)
		return true, len(left) == 0
	})
}

func TestTheRunnerRefusesAQueuedRowOfAKindWithNoRuleAndDeletesTheKindsItsRulesDelete(t *testing.T) {
	t.Parallel()
	st := runnerStore(t)
	known := queueOutbox(t, st, "notice", "LEGION-1", `{}`)
	// The targets of these tests decode no gateway_class; waysback.OutboxRules deletes it.
	gateway := queueOutbox(t, st, "gateway_class", "LEGION-1", `{}`)
	newer := queueOutbox(t, st, "kind_of_a_newer_release", "ACME-4", `{}`)
	before := databaseState(t, st)
	for _, plan := range []bool{true, false} {
		result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t)), Plan: plan})
		if result.Code != waysback.ExitRefused || !strings.Contains(out, "kind_of_a_newer_release") || !strings.Contains(out, "OutboxRules") {
			t.Fatalf("plan %t: the runner exited %d, want 3 and a refusal that names kind_of_a_newer_release and the table", plan, result.Code)
		}
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
	}
	execAll(t, st, `delete from outbox where id = `+strconv.FormatInt(newer, 10))
	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t))})
	if result.Code != waysback.ExitDone {
		t.Fatalf("with no row of a kind that has no rule the runner exited %d, want 0", result.Code)
	}
	if !queued(t, st, known) || queued(t, st, gateway) {
		t.Errorf("after the run notice queued %t, want true; gateway_class queued %t, want false", queued(t, st, known), queued(t, st, gateway))
	}
	if result.Deleted["gateway_class"] != 1 || !strings.Contains(out, "gateway_class") {
		t.Errorf("the runner reports deleting %v, want the 1 row of gateway_class", result.Deleted)
	}
}

func TestTheRunnersDeletesAreUndoneByALaterRefusal(t *testing.T) {
	t.Parallel()
	st := runnerStore(t)
	gateway := queueOutbox(t, st, "gateway_class", "LEGION-1", `{}`)
	set := plantMigrations(t, st, plantWithTable(plantedVersion+1, "refusing", "runner_refusing", 1,
		"do $$ begin raise exception using errcode = 'LGW99', message = 'refuses after the deletes'; end $$;"))
	if result, _ := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t)), Migrations: set}); result.Code != waysback.ExitRefused {
		t.Fatalf("the runner exited %d, want 3", result.Code)
	}
	if !queued(t, st, gateway) {
		t.Fatal("the delete of a gateway_class row stayed after a later way back refused")
	}
}

func TestTheRunnerDeletesTheRowsOfAKindThatItsProcedureLeaves(t *testing.T) {
	t.Parallel()
	st := runnerStore(t)
	row := queueOutbox(t, st, "attestation_record", "LEGION-1", `{}`)
	const file, deletes = "attestation_record_way_back.sql", "delete from outbox where kind = 'attestation_record' and project = '<PROJECT>';\n"
	files := SQLFiles()
	if !strings.Contains(files[file], deletes) {
		t.Fatalf("%s does not delete the rows of its kind; the test's premise, a procedure that leaves them, needs that line", file)
	}
	files[file] = strings.Replace(files[file], deletes, "", 1)
	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t), file), SQLFiles: files})
	if result.Code != waysback.ExitDone {
		t.Fatalf("the runner exited %d, want 0:\n%s", result.Code, out)
	}
	if !slices.ContainsFunc(result.Procedures, func(p waysback.ProcedureRun) bool { return p.File == file }) {
		t.Fatalf("the runner ran the procedures %v, want %s", result.Procedures, file)
	}
	if queued(t, st, row) {
		t.Error("the attestation_record row that its procedure left is still queued after the run")
	}
}

func TestTheRunnerHoldsEveryDaemonOfTheDatabaseOff(t *testing.T) {
	t.Parallel()
	t.Run("a daemon of another project beside a run for one project", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st := runnerStore(t)
		legion := queueOutbox(t, st, "state_change", "LEGION", fmt.Sprintf(generationOnly, "LEGION"))
		infra := queueOutbox(t, st, "state_change", "INFRA", fmt.Sprintf(generationOnly, "INFRA"))
		hold, err := st.TakeProject(ctx, "LEGION", ProjectLockOptions{})
		if err != nil {
			t.Fatal(err)
		}
		o := waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion), "generation_way_back.sql"), Projects: []string{"INFRA"}}
		for _, plan := range []bool{true, false} {
			o.Plan = plan
			if result, out := runTheRunner(t, st, o); result.Code != waysback.ExitRefused || !strings.Contains(out, "LEGION") {
				t.Fatalf("plan %t: with LEGION's daemon running the run for INFRA exited %d, want 3 and a refusal naming LEGION", plan, result.Code)
			}
		}
		if !queued(t, st, legion) || !queued(t, st, infra) {
			t.Fatal("a refused run deleted a queued state change")
		}
		if err := hold.Release(ctx); err != nil {
			t.Fatal(err)
		}
		holdsGone(t, st)
		o.Plan = false
		if result, _ := runTheRunner(t, st, o); result.Code != waysback.ExitDone {
			t.Fatalf("once LEGION's daemon stopped the run for INFRA exited %d, want 0", result.Code)
		}
		if !queued(t, st, legion) || queued(t, st, infra) {
			t.Errorf("after the run for INFRA: LEGION's row queued %t, want true; INFRA's queued %t, want false", queued(t, st, legion), queued(t, st, infra))
		}
	})

	t.Run("a write in flight under the leader gate", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st := runnerStore(t)
		execAll(t, st, `insert into leader (project, epoch) values ('OTHER', 1)`)
		writer := sideSession(t, st, "a daemon's write")
		tx, err := writer.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared(1208002, hashtext('OTHER'))`); err != nil {
			t.Fatal(err)
		}
		for _, plan := range []bool{true, false} {
			if result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t)), Plan: plan}); result.Code != waysback.ExitRefused || !strings.Contains(out, "OTHER") {
				t.Fatalf("plan %t: with a write of OTHER in flight the runner exited %d, want 3 and a refusal naming OTHER", plan, result.Code)
			}
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if result, _ := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t))}); result.Code != waysback.ExitDone {
			t.Fatalf("once the write ended the runner exited %d, want 0", result.Code)
		}
	})

	t.Run("a daemon that lost its hold commits nothing after the run", func(t *testing.T) {
		t.Parallel()
		st := runnerStore(t)
		execAll(t, st, `insert into leader (project, epoch, boot) values ('LEGION', 3, 9)`)
		if result, _ := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t))}); result.Code != waysback.ExitDone {
			t.Fatalf("the runner exited %d, want 0", result.Code)
		}
		if got := rowsAsText(t, st, `select project || ' ' || epoch || ' ' || coalesce(boot::text, 'none') from leader`); !slices.Equal(got, []string{"LEGION 4 none"}) {
			t.Fatalf("after the run the leader rows read %q, want LEGION's epoch moved on to 4 with no boot", got)
		}
	})

	t.Run("a daemon that starts while the ways back run", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st := runnerStore(t)
		gate := sideSession(t, st, "the test's gate")
		if _, err := gate.Exec(ctx, `select pg_advisory_lock(4242)`); err != nil {
			t.Fatal(err)
		}
		set := plantMigrations(t, st, plantWithTable(plantedVersion+1, "waits", "runner_waits", 1, "select pg_advisory_xact_lock(4242);"))
		type ran struct {
			result waysback.Result
			out    string
		}
		done := make(chan ran, 1)
		go func() {
			result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
			done <- ran{result, out}
		}()
		testwait.Until(t, "the way back to wait on the test's gate", func() (bool, bool) {
			waiting := rowsAsText(t, st, `select 'waits' from pg_locks where locktype = 'advisory' and not granted and classid = 0 and objid = 4242 and objsubid = 1
				and database = (select oid from pg_database where datname = current_database())`)
			return true, len(waiting) == 1
		})
		newcomer := sideSession(t, st, "legion NEWCOMER boot 1 pid 7 host test")
		if _, err := newcomer.Exec(ctx, `select pg_advisory_lock(hashtextextended('legion.daemon:NEWCOMER', 0))`); err != nil {
			t.Fatal(err)
		}
		if _, err := gate.Exec(ctx, `select pg_advisory_unlock(4242)`); err != nil {
			t.Fatal(err)
		}
		var got ran
		select {
		case got = <-done:
		case <-testwait.Context(t).Done():
			t.Fatal("the runner did not return")
		}
		if got.result.Code != waysback.ExitRefused || !strings.Contains(got.out, "NEWCOMER") {
			t.Fatalf("with a daemon of NEWCOMER started during the run the runner exited %d, want 3 and a refusal naming NEWCOMER", got.result.Code)
		}
		if !slices.Equal(rowsAsText(t, st, `select count(*)::text from runner_waits`), []string{"1"}) {
			t.Fatal("the refused run kept its way back's drop of runner_waits")
		}
	})
}

func TestTheRunnerKeepsNoWriteOfAProcedureThatCommitsAfterACarriageReturn(t *testing.T) {
	t.Parallel()
	st := runnerStore(t)
	execAll(t, st, `create table runner_escape (id int)`)
	queueOutbox(t, st, "notice", "LEGION-1", `{}`)
	files := SQLFiles()
	files["generation_way_back.sql"] = "insert into runner_escape values (2); -- a comment\rCOMMIT;\rselect 2;\n"
	set := plantMigrations(t, st, plantWithTable(plantedVersion+1, "refusing", "runner_refusing", 1,
		"do $$ begin raise exception using errcode = 'LGW99', message = 'refuses after the procedure'; end $$;"))
	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion), "generation_way_back.sql"), Migrations: set, SQLFiles: files})
	if result.Code != waysback.ExitRefused || !strings.Contains(out, "generation_way_back.sql") || !strings.Contains(out, "COMMIT") {
		t.Fatalf("the runner exited %d, want 3 and a refusal that names generation_way_back.sql and its COMMIT", result.Code)
	}
	if got := rowsAsText(t, st, `select count(*)::text from runner_escape`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("runner_escape holds %v rows after the refusal, want 0", got)
	}
}

// TestTheRunnerRunsAProcedureForEachProjectOfEveryTableThatNamesOne reads a project from a column
// named project, and STEPS from the issue key of a step run alone: step_starts has no project
// column, and no issue row of STEPS exists.
func TestTheRunnerRunsAProcedureForEachProjectOfEveryTableThatNamesOne(t *testing.T) {
	t.Parallel()
	st := runnerStore(t)
	execAll(t, st, `insert into state_publication (project) values ('OTHER')`,
		`insert into flow_boots (project, first_boot_at) values ('FLOW', now())`,
		`insert into state_admission_blocks (project, block) values ('BLOCKS', '{}')`,
		`insert into step_starts (issue, generation, task, kind, attempt.place, attempt.starts, claim, run, entry, branch, role)
			values ('STEPS-1', 1, 'default', 'step', 1, 1, 'legion-steps-steps-1-implementer', 'ended', 0, 'legion/STEPS-1', 'implementer')`)
	if got := rowsAsText(t, st, `select key from issues where project = 'STEPS'`); len(got) != 0 {
		t.Fatalf("issues holds %q for STEPS, want none, so that only step_starts names STEPS", got)
	}
	result, _ := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t), "generation_way_back.sql")})
	if result.Code != waysback.ExitDone {
		t.Fatalf("the runner exited %d, want 0", result.Code)
	}
	i := slices.IndexFunc(result.Procedures, func(p waysback.ProcedureRun) bool { return p.File == "generation_way_back.sql" })
	if i < 0 || !slices.Equal(result.Procedures[i].Projects, []string{"BLOCKS", "FLOW", "OTHER", "STEPS"}) {
		t.Fatalf("the runner reports the procedures %+v, want generation_way_back.sql for BLOCKS, FLOW, OTHER and STEPS", result.Procedures)
	}
}

func TestTheRunnerPrintsEachNoticeOfAWayBack(t *testing.T) {
	t.Parallel()
	st := runnerStore(t)
	noticing := plantWithTable(plantedVersion+1, "noticing", "runner_noticing", 1,
		"do $$ begin raise notice 'the issues to set back to todo: %', 'LEGION-7, LEGION-9'; end $$;")
	set := plantMigrations(t, st, noticing)
	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
	if result.Code != waysback.ExitDone {
		t.Fatalf("the runner exited %d, want 0", result.Code)
	}
	if !strings.Contains(out, "the issues to set back to todo: LEGION-7, LEGION-9") || !strings.Contains(out, "NOTICE from "+strings.TrimSuffix(noticing.Name, ".up.sql")) {
		t.Fatalf("the output does not hold the way back's notice under the name of %s", noticing.Name)
	}
}

func TestTheRunnerSaysTheOutcomeIsUnknownWhereTheCommitsReplyIsLost(t *testing.T) {
	t.Parallel()
	st := runnerStore(t)
	proxied, fault := testdb.CommitFaults(t, st.Pool().Config().ConnString())
	fired := fault.Cut("legion ways-back", testdb.CutAfterCommitRefusing)
	result, out := runTheRunner(t, st, waysback.Options{DSN: proxied, Manifest: runnerManifest(belowTaskway(t))})
	testdb.Met(t, fired)
	if result.Code != waysback.ExitOutcomeUnknown || !errors.Is(result.Err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("the runner exited %d with %v, want %d and %v: exit 1 says that no write committed", result.Code, result.Err, waysback.ExitOutcomeUnknown, pg.ErrCommitOutcomeUnknown)
	}
	if _, named := lostRecordXID(out); !named || strings.Contains(out, "--plan") || strings.Contains(out, "changed nothing") {
		t.Errorf("the output holds no line that agent-infra's staging gate reads as lost_record, naming the transaction to read with legiond ways-back --outcome, or says --plan reads the outcome, or says the run changed nothing:\n%s", out)
	}
	if slices.Contains(rowsAsText(t, st, `select version::text from schema_version`), "20261230032324") {
		t.Fatal("the store holds 20261230032324: the test's premise, a commit that landed, does not hold")
	}
}

func TestTheRunnerExitsOneWhereItsCommitNeverReachedTheServer(t *testing.T) {
	t.Parallel()
	st := runnerStore(t)
	before := databaseState(t, st)
	proxied, fault := testdb.CommitFaults(t, st.Pool().Config().ConnString())
	fired := fault.Cut("legion ways-back", testdb.CutBeforeCommit)
	result, out := runTheRunner(t, st, waysback.Options{DSN: proxied, Manifest: runnerManifest(belowTaskway(t))})
	testdb.Met(t, fired)
	if result.Code != waysback.ExitError || !strings.Contains(out, "rolled back") {
		t.Fatalf("with a COMMIT that never reached the server the runner exited %d, want 1 and the word that the transaction rolled back", result.Code)
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("a run that exited 1 kept a write: extra %q; missing %q", extra, missing)
	}
}

func TestTheRunnerRefusesAProjectWhoseWorkTheTaskWorkflowImportTook(t *testing.T) {
	t.Parallel()
	target := func(t *testing.T) waysback.Manifest {
		return runnerManifest(runnerVersions(t, func(v int) bool { return v != taskWorkflowImportsVersion }))
	}
	seed := func(t *testing.T, st *Store, project, state string) {
		t.Helper()
		execAll(t, st, fmt.Sprintf(`begin;
			alter table task_workflow_imports disable trigger user;
			insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
			values ('%[1]s-1', '%[1]s', gen_random_uuid(), 1, '[]', '{}', %[2]s);
			alter table task_workflow_imports enable trigger user;
			commit;`, project, state))
	}
	for _, tc := range []struct{ name, state, says string }{
		{name: "an import with Dispatch's receipt", state: `'{}', '{"import_id": "x"}', now()`, says: "issues imported with Dispatch's receipt: 1"},
		{name: "an import sent with no receipt", state: `'{}', null, null`, says: "issues whose import was prepared and may have been sent to Dispatch, with no receipt: 1"},
		{name: "work the upgrade staged and sent nowhere", state: `null, null, null`, says: "issues staged for the import: 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := runnerStore(t)
			seed(t, st, "LEGION", tc.state)
			before := databaseState(t, st)
			for _, plan := range []bool{true, false} {
				result, out := runTheRunner(t, st, waysback.Options{Manifest: target(t), Plan: plan})
				if result.Code != waysback.ExitRefused || !strings.Contains(out, "project LEGION cannot go back past 20261228153458_task_workflow_imports") || !strings.Contains(out, tc.says) {
					t.Fatalf("the runner (plan %t) exited %d, want 3 and a refusal of project LEGION past 20261228153458_task_workflow_imports that says %q", plan, result.Code, tc.says)
				}
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
			}
		})
	}
	for _, tc := range []struct {
		name     string
		seeded   string
		projects []string
	}{
		{name: "control: no project's work in the task workflow"},
		{name: "control: the work of a project that stays on this release", seeded: "OTHER", projects: []string{"LEGION"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := runnerStore(t)
			if tc.seeded != "" {
				seed(t, st, tc.seeded, `'{}', '{}', now()`)
			}
			result, _ := runTheRunner(t, st, waysback.Options{Manifest: target(t), Projects: tc.projects})
			if result.Code != waysback.ExitDone {
				t.Fatalf("the runner exited %d, want 0", result.Code)
			}
			if got := selectedNames(result); !slices.Equal(got, []string{"20261228153458_task_workflow_imports"}) || !slices.Equal(result.Kept, []int{taskWorkflowImportsVersion}) {
				t.Fatalf("the run selected %q and kept %v, want 20261228153458_task_workflow_imports selected and kept recorded", got, result.Kept)
			}
		})
	}
}
