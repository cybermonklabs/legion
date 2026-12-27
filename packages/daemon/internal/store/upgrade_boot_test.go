package store

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const bootPrecheckProject = "LEGION"

func precheckWith(status string, checks ...UpgradeCheck) UpgradePrecheck {
	return UpgradePrecheck{Status: status, Checks: checks, Findings: []UpgradeFinding{}, SuspensionVersions: []SuspensionVersion{}}
}

// A check the store cannot run because a migration still pending builds what it reads does not
// stop the boot: that version's own transaction checks it. Every other unknown does stop it, and
// so does a refusal.
func TestAnUnknownCheckStopsTheBootUnlessAPendingMigrationStillBuildsWhatItReads(t *testing.T) {
	t.Parallel()
	holds := UpgradeCheckVersions(CheckObsoleteHolds)
	if len(holds) == 0 {
		t.Fatalf("the %s check names no version, so this test cannot tell a deferred check from a stopping one", CheckObsoleteHolds)
	}
	first := slices.Min(holds)
	census := UpgradeCheckVersions(CheckWriterCensus)
	if len(census) != 0 {
		t.Fatalf("the %s check names the versions %v, and this test takes it as the check that names none", CheckWriterCensus, census)
	}
	clean := UpgradeCheck{Name: CheckWriterCensus, Status: UpgradeClean}

	for _, row := range []struct {
		name    string
		result  UpgradePrecheck
		pending []int64
		stops   bool
	}{
		{name: "every check clean", result: precheckWith(UpgradeClean, clean), pending: []int64{first}},
		{name: "a refusal", result: precheckWith(UpgradeRefused, clean,
			UpgradeCheck{Name: CheckObsoleteHolds, Status: UpgradeRefused}), pending: []int64{first - 1, first}, stops: true},
		{name: "unknown for a schema a pending migration builds", result: precheckWith(UpgradeUnknown, clean,
			UpgradeCheck{Name: CheckObsoleteHolds, Status: UpgradeUnknown, code: PrecheckErrorSchema}), pending: []int64{first - 1, first}},
		{name: "uninitialized for a schema a pending migration builds", result: precheckWith(UpgradeUnknown, clean,
			UpgradeCheck{Name: CheckObsoleteHolds, Status: CheckUninitialized, code: PrecheckErrorSchema}), pending: []int64{first - 1, first}},
		{name: "unknown for a schema no pending migration builds", result: precheckWith(UpgradeUnknown, clean,
			UpgradeCheck{Name: CheckObsoleteHolds, Status: UpgradeUnknown, code: PrecheckErrorSchema}), pending: []int64{first}, stops: true},
		{name: "unknown for a reason that is not the schema", result: precheckWith(UpgradeUnknown, clean,
			UpgradeCheck{Name: CheckObsoleteHolds, Status: UpgradeUnknown, code: PrecheckErrorQuery}), pending: []int64{first - 1, first}, stops: true},
		{name: "a check of no version of its own unknown for a schema", result: precheckWith(UpgradeUnknown,
			UpgradeCheck{Name: CheckWriterCensus, Status: UpgradeUnknown, code: PrecheckErrorSchema}), pending: []int64{first - 1, first}, stops: true},
		{name: "a refusal beside a deferred unknown", result: precheckWith(UpgradeRefused,
			UpgradeCheck{Name: CheckWriterCensus, Status: UpgradeRefused},
			UpgradeCheck{Name: CheckObsoleteHolds, Status: UpgradeUnknown, code: PrecheckErrorSchema}), pending: []int64{first - 1, first}, stops: true},
		{name: "a status no check at all explains", result: precheckWith(UpgradeUnknown),
			pending: []int64{first - 1, first}, stops: true},
		{name: "a status every check denies", result: precheckWith(UpgradeRefused, clean,
			UpgradeCheck{Name: CheckObsoleteHolds, Status: CheckAlreadyApplied}), pending: []int64{first - 1, first}, stops: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := upgradeStopsTheBoot(row.result, row.pending); got != row.stops {
				t.Fatalf("a precheck of %q over the pending versions %v stops the boot = %t, want %t", row.name, row.pending, got, row.stops)
			}
		})
	}
}

// The refusal an operator reads names the precheck's status, its error code, the version that
// refused and every finding, with the projects a writer census finding names.
func TestTheBootsRefusalNamesThePrecheckAndNothingElse(t *testing.T) {
	t.Parallel()
	code := PrecheckErrorWriterUnknown
	refused := &UpgradeRefusedError{Version: idleReleaseRemovedVersion, Result: UpgradePrecheck{
		Status: UpgradeRefused,
		Error:  &code,
		Checks: []UpgradeCheck{{Name: CheckWriterCensus, Status: UpgradeRefused}},
		Findings: []UpgradeFinding{{Migration: idleReleaseRemovedVersion, Condition: "claims_suspended_by_operator",
			Rows: 2, Issues: []string{"LEGION-1", "LEGION-2"}, Projects: []string{"OTHER"}}},
	}}

	text := refused.Error()

	for _, named := range []string{UpgradeRefused, code, strconv.Itoa(idleReleaseRemovedVersion),
		"claims_suspended_by_operator", "2", "LEGION-1", "LEGION-2", "OTHER"} {
		if !strings.Contains(text, named) {
			t.Errorf("the refusal %q does not name %q", text, named)
		}
	}
	if strings.Contains(text, "dsn") || strings.Contains(text, "postgres") {
		t.Errorf("the refusal %q names a connection setting", text)
	}
	clean := (&UpgradeRefusedError{Result: UpgradePrecheck{Status: UpgradeUnknown}}).Error()
	if !strings.Contains(clean, "none") || strings.Contains(clean, "at migration") {
		t.Errorf("a refusal with no error code and no version reads %q, want it to name no code as none and no version at all", clean)
	}
}

func lossyBootStore(t *testing.T) (*Store, string) {
	t.Helper()
	dsn := emptyDatabase(t)
	st, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store of the release before the lossy migrations: %v", err)
	}
	t.Cleanup(st.Close)
	migrateThrough(t, st, idleReleaseRemovedVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'implementing', 1, 'in_progress', 'A', 1, 1)`)
	return st, dsn
}

const seedTheStoppedClaim = `insert into claims (token, project, tree, issue, role, generation, state, suspended_by,
	session, session_file, locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
	values ('legion-legion-legion-1-implementer', 'legion', 'LEGION-1', 'LEGION-1', 'implementer', 1, 'suspended', 'operator',
		'ses_one', 'ses_one.jsonl', jsonb_build_object('runtime', 'tmux', 'claim', 'legion-legion-legion-1-implementer',
		'incarnation', '1:2'), 0, 0, 0, 0)`

func schemaVersionRows(t *testing.T, st *Store) []string {
	t.Helper()
	return rowsAsText(t, st, "select version::text from schema_version order by version")
}

func newestEmbeddedVersion(t *testing.T) int {
	t.Helper()
	all, err := migrations.All()
	if err != nil || len(all) == 0 {
		t.Fatalf("read the embedded migrations: %d, %v", len(all), err)
	}
	return all[len(all)-1].Version
}

// The upgrade the boot refuses is lossy: run without the backstop it rewrites why the claim was
// stopped and drops the column that held it, so nothing reads the reason again.
func TestTheUpgradeTheBootRefusesLosesWhyTheClaimWasStopped(t *testing.T) {
	t.Parallel()
	st, _ := lossyBootStore(t)
	execAll(t, st, seedTheStoppedClaim)
	if got := rowsAsText(t, st, `select suspended_by from claims`); !slices.Equal(got, []string{"operator"}) {
		t.Fatalf("the seeded claim records %q as the reason it was stopped, want the operator's: the case is not seeded", got)
	}

	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the store without the backstop: %v", err)
	}

	if got := rowsAsText(t, st, `select column_name from information_schema.columns
		where table_schema = current_schema() and table_name = 'claims' and column_name = 'suspended_by'`); len(got) != 0 {
		t.Fatalf("claims still holds %q after the upgrade, so this upgrade loses nothing and the refusal under test guards nothing", got)
	}
	if got := rowsAsText(t, st, `select state from claims`); !slices.Equal(got, []string{"queued"}) {
		t.Fatalf("the claim stands %q after the upgrade, want it queued with its reason gone", got)
	}
}

// A boot on a store that holds a row a lossy migration would rewrite refuses, and leaves the
// recorded versions and the schema as they were.
func TestTheBootRefusesAnUpgradeThatWouldLoseWhyAClaimWasStopped(t *testing.T) {
	t.Parallel()
	st, _ := lossyBootStore(t)
	execAll(t, st, seedTheStoppedClaim)
	recorded, shape := schemaVersionRows(t, st), schemaShape(t, st)

	applied, err := st.MigrateForBoot(t.Context(), bootPrecheckProject)

	var refused *UpgradeRefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("the boot's migration of a store holding a stopped claim applied %d, %v; want an *UpgradeRefusedError", applied, err)
	}
	if applied != 0 {
		t.Errorf("the refused boot applied %d migrations, want none", applied)
	}
	if refused.Result.Status != UpgradeRefused || len(refused.Result.Findings) == 0 {
		t.Fatalf("the refusal reads %q, want a refused status with at least one finding", refused.Error())
	}
	guarded := UpgradeGuardedVersions()
	for _, finding := range refused.Result.Findings {
		if finding.Migration != 0 && !slices.Contains(guarded, finding.Migration) {
			t.Errorf("a finding names migration %d, which is no guarded version of %v", finding.Migration, guarded)
		}
	}
	if got := schemaVersionRows(t, st); !slices.Equal(got, recorded) {
		t.Errorf("schema_version records %d versions after the refusal, want the %d it held", len(got), len(recorded))
	}
	if extra, missing := shapeDiff(schemaShape(t, st), shape); len(extra)+len(missing) != 0 {
		t.Errorf("the refused boot changed the schema; it added %q and took away %q", extra, missing)
	}
}

// The same store without that row migrates to the end.
func TestTheBootMigratesAStoreThatWouldLoseNothing(t *testing.T) {
	t.Parallel()
	st, _ := lossyBootStore(t)
	newest := newestEmbeddedVersion(t)

	applied, err := st.MigrateForBoot(t.Context(), bootPrecheckProject)

	if err != nil || applied == 0 {
		t.Fatalf("the boot's migration of a store that would lose nothing applied %d, %v; want every pending migration", applied, err)
	}
	if got := schemaVersionRows(t, st); !slices.Contains(got, strconv.Itoa(newest)) {
		t.Fatalf("schema_version does not record %d, the newest embedded migration, after the boot migrated", newest)
	}
}

// A database that records no version yet has nothing to lose, so the boot migrates it with no
// check, and a store that is already at the newest version migrates nothing.
func TestTheBootMigratesAFreshDatabaseAndAStoreWithNoGuardedVersionPending(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	newest := newestEmbeddedVersion(t)

	applied, err := st.MigrateForBoot(t.Context(), bootPrecheckProject)

	if err != nil || applied == 0 {
		t.Fatalf("the boot's migration of a fresh database applied %d, %v; want every embedded migration", applied, err)
	}
	if got := schemaVersionRows(t, st); !slices.Contains(got, strconv.Itoa(newest)) {
		t.Fatalf("schema_version does not record %d, the newest embedded migration, after a fresh database booted", newest)
	}
	again, err := st.MigrateForBoot(t.Context(), bootPrecheckProject)
	if err != nil || again != 0 {
		t.Fatalf("a second boot's migration applied %d, %v; want none and no check: no guarded version is pending", again, err)
	}
}

// The stores of hotfix_store_boot_test.go boot through MigrateForBoot as they boot through
// Migrate: the checks whose own prerequisite a pending migration still builds hold neither back.
func TestTheHotfixAndEarlySerialStoresBootThroughThePrecheck(t *testing.T) {
	t.Parallel()
	hotfixDSN := emptyDatabase(t)
	migrateHotfixStore(t, hotfixDSN)
	for _, row := range []struct{ name, dsn string }{
		{name: "the v34.1.0 hotfix store", dsn: hotfixDSN},
		{name: "the store that recorded the serial migration early", dsn: earlySerialDatabase(t)},
	} {
		t.Run(row.name, func(t *testing.T) {
			st, err := Open(t.Context(), row.dsn)
			if err != nil {
				t.Fatalf("open %s: %v", row.name, err)
			}
			t.Cleanup(st.Close)

			applied, err := st.MigrateForBoot(t.Context(), bootPrecheckProject)

			if err != nil || applied == 0 {
				t.Fatalf("the boot's migration of %s applied %d, %v; want every pending migration", row.name, applied, err)
			}
			if got := schemaVersionRows(t, st); !slices.Contains(got, strconv.Itoa(newestEmbeddedVersion(t))) {
				t.Fatalf("%s does not record the newest embedded migration after it booted", row.name)
			}
		})
	}
}

func withoutPoolKeys(t *testing.T, dsn string) string {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("the test database's URL does not parse: %v", err)
	}
	query := parsed.Query()
	for key := range query {
		if strings.HasPrefix(key, "pool_") {
			query.Del(key)
		}
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

const claimsLockWaiters = `select count(*) from pg_locks l join pg_class c on c.oid = l.relation
	where not l.granted and c.relname = 'claims'`

func waitingOnClaims(t *testing.T, st *Store) int {
	t.Helper()
	var waiting int
	if err := st.Pool().QueryRow(context.Background(), claimsLockWaiters).Scan(&waiting); err != nil {
		t.Fatalf("count the sessions waiting for a lock on claims: %v", err)
	}
	return waiting
}

// A writer that commits between the read-only pre-check and the version's own transaction is not
// lost: the version's share lock holds its transaction back, and the recheck inside the
// transaction sees the row and refuses with nothing recorded. Its control is the same writer
// rolling back, after which the migration runs to the end.
func TestAWriteThatLandsAfterThePreCheckIsCaughtInsideTheVersionsTransaction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		commits bool
	}{
		{name: "the writer commits", commits: true},
		{name: "the writer rolls back"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			st, dsn := lossyBootStore(t)
			writer, err := pgx.Connect(ctx, withoutPoolKeys(t, dsn))
			if err != nil {
				t.Fatalf("connect the writer: %v", err)
			}
			defer writer.Close(context.Background())
			tx, err := writer.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the writer's transaction: %v", err)
			}
			if _, err := tx.Exec(ctx, seedTheStoppedClaim); err != nil {
				t.Fatalf("insert the stopped claim the writer holds uncommitted: %v", err)
			}

			type outcome struct {
				applied int
				err     error
			}
			done := make(chan outcome, 1)
			go func() {
				applied, err := st.MigrateForBoot(ctx, bootPrecheckProject)
				done <- outcome{applied: applied, err: err}
			}()
			testwait.Eventually(t, "the migration to wait for the writer's lock on claims", func() bool {
				return waitingOnClaims(t, st) > 0
			})
			if row.commits {
				err = tx.Commit(ctx)
			} else {
				err = tx.Rollback(ctx)
			}
			if err != nil {
				t.Fatalf("end the writer's transaction: %v", err)
			}

			ended := testwait.Receive(t, "the boot's migration to answer", done)
			var refused *UpgradeRefusedError
			switch {
			case row.commits && !errors.As(ended.err, &refused):
				t.Fatalf("the boot's migration over a write that landed after the pre-check applied %d, %v; want an *UpgradeRefusedError",
					ended.applied, ended.err)
			case row.commits && refused.Version == 0:
				t.Fatalf("the refusal %q names no version, want the version whose own transaction read the write", refused.Error())
			case row.commits:
				if got := schemaVersionRows(t, st); slices.Contains(got, strconv.FormatInt(refused.Version, 10)) {
					t.Fatalf("schema_version records %d after the version's transaction refused, want it unrecorded", refused.Version)
				}
			case ended.err != nil || ended.applied == 0:
				t.Fatalf("the boot's migration over a write that rolled back applied %d, %v; want every pending migration",
					ended.applied, ended.err)
			}
		})
	}
}
