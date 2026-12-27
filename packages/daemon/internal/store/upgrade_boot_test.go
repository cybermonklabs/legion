package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const bootPrecheckProject = "LEGION"

func precheckWith(status string, checks ...UpgradeCheck) UpgradePrecheck {
	return UpgradePrecheck{Status: status, Checks: checks, Findings: []UpgradeFinding{}, SuspensionVersions: []SuspensionVersion{}}
}

// A check the store cannot run because a migration still pending builds what it reads does not
// stop the boot: that version's own transaction checks it. Every other unknown does stop it, and
// so does a refusal, whether the boot then converts the store or migrates it file by file; the
// conversion's capture lifts only suspension_preservation's refusals, not a read it could not make.
func TestAnUnknownCheckStopsTheBootUnlessAPendingMigrationStillBuildsWhatItReads(t *testing.T) {
	t.Parallel()
	holds := UpgradeCheckVersions(CheckObsoleteHolds)
	if len(holds) == 0 {
		t.Fatalf("the %s check names no version, so this test cannot tell a deferred check from a stopping one", CheckObsoleteHolds)
	}
	first := slices.Min(holds)
	suspensions := UpgradeCheckVersions(CheckSuspensionPreservation)
	if len(suspensions) == 0 {
		t.Fatalf("the %s check names no version, so this test cannot tell a deferred check from a stopping one", CheckSuspensionPreservation)
	}
	firstSuspension := slices.Min(suspensions)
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
		{name: "suspension_preservation unknown for a reason that is not the schema", result: precheckWith(UpgradeUnknown, clean,
			UpgradeCheck{Name: CheckSuspensionPreservation, Status: UpgradeUnknown, code: PrecheckErrorQuery}),
			pending: []int64{firstSuspension - 1, firstSuspension}, stops: true},
		{name: "suspension_preservation unknown for a schema a pending migration builds", result: precheckWith(UpgradeUnknown, clean,
			UpgradeCheck{Name: CheckSuspensionPreservation, Status: UpgradeUnknown, code: PrecheckErrorSchema}),
			pending: []int64{firstSuspension - 1, firstSuspension}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := upgradeStopsTheBoot(row.result, row.pending); got != row.stops {
				t.Errorf("a precheck of %q over the pending versions %v stops the boot = %t, want %t", row.name, row.pending, got, row.stops)
			}
			if got := conversionRefusal(row.result, row.pending, nil) != nil; got != row.stops {
				t.Errorf("a precheck of %q over the pending versions %v stops the conversion = %t, want %t", row.name, row.pending, got, row.stops)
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

const unembeddedVersion = 29990101000000

// A boot of a store that records a version this build does not embed stops before any schema
// change, so no lossy file runs uncaptured: a stopped claim makes it a refusal, which beats
// unknown, and with no such claim it is unknown; each names the version, and neither changes the
// store's logical dump. The same store without that version converts, and its dump changes.
func TestTheBootStopsBeforeAnySchemaChangeOnAVersionSetNoConversionRecognises(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		unembedded, stopped bool
		status              string
	}{
		{name: "an unembedded version and a stopped claim", unembedded: true, stopped: true, status: UpgradeRefused},
		{name: "an unembedded version", unembedded: true, status: UpgradeUnknown},
		{name: "a stopped claim and no unembedded version", stopped: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := lossyBootStore(t)
			if row.stopped {
				execAll(t, st, seedTheStoppedClaim)
			}
			if row.unembedded {
				execAll(t, st, "insert into schema_version (version) values ("+strconv.Itoa(unembeddedVersion)+")")
			}
			schema, data := logicalDump(t, dsn, "--schema-only"), logicalDump(t, dsn, "--data-only")

			applied, err := st.MigrateForBoot(t.Context(), bootPrecheckProject)

			if !row.unembedded {
				if err != nil || applied == 0 {
					t.Fatalf("the boot of a store whose versions are all embedded applied %d, %v; want the conversion", applied, err)
				}
				if logicalDump(t, dsn, "--schema-only") == schema {
					t.Fatal("the converted store's schema dump is unchanged, so an unchanged dump shows nothing")
				}
				return
			}
			var refused *UpgradeRefusedError
			if !errors.As(err, &refused) || applied != 0 {
				t.Fatalf("the boot of a store recording %d applied %d, %v; want an *UpgradeRefusedError and nothing applied", unembeddedVersion, applied, err)
			}
			if refused.Result.Status != row.status {
				t.Errorf("the refusal %q has the status %q, want %q", refused.Error(), refused.Result.Status, row.status)
			}
			if !slices.Equal(refused.Unrecognised, []int{unembeddedVersion}) || !strings.Contains(refused.Error(), strconv.Itoa(unembeddedVersion)) {
				t.Errorf("the refusal %q names the versions %v, want %d", refused.Error(), refused.Unrecognised, unembeddedVersion)
			}
			if logicalDump(t, dsn, "--schema-only") != schema {
				t.Error("the stopped boot changed the schema dump")
			}
			if logicalDump(t, dsn, "--data-only") != data {
				t.Error("the stopped boot changed the data dump")
			}
		})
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

// A writer that commits between the read-only pre-check and the conversion is not lost: the
// conversion's access exclusive lock holds its transaction back, and the capture inside the
// transaction holds the row it committed. Its control is the same writer rolling back, after
// which the conversion captures nothing.
func TestAWriteThatLandsAfterThePreCheckIsHeldBackAndCaptured(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		commits       bool
	}{
		{name: "the writer commits", project: "LATEWRITE", commits: true},
		{name: "the writer rolls back", project: "LATEROLLBACK"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			seed, dsn := lossyBootStore(t)
			writer := sessionOn(t, seed.Pool().Config().ConnConfig, "a writer of the stopped claim")
			tx, err := writer.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the writer's transaction: %v", err)
			}
			if _, err := tx.Exec(ctx, seedTheStoppedClaim); err != nil {
				t.Fatalf("insert the stopped claim the writer holds uncommitted: %v", err)
			}
			st := bootingStore(t, dsn, row.project)

			done := bootInBackground(ctx, st, row.project, capturingSteps(&stepLog{}))
			testwait.Eventually(t, "the conversion to wait for the writer's lock on claims", func() bool {
				return waitingOnClaims(t, seed) > 0
			})
			if row.commits {
				err = tx.Commit(ctx)
			} else {
				err = tx.Rollback(ctx)
			}
			if err != nil {
				t.Fatalf("end the writer's transaction: %v", err)
			}

			ended := testwait.Receive(t, "the boot's conversion to answer", done)
			if ended.err != nil || ended.applied == 0 {
				t.Fatalf("the boot's conversion over a write that ended after the pre-check applied %d, %v", ended.applied, ended.err)
			}
			want := []string{}
			if row.commits {
				want = append(want, "legion-legion-legion-1-implementer")
			}
			if got := capturedClaims(t, seed); !slices.Equal(got, want) {
				t.Errorf("the capture holds the claims %v, want %v", got, want)
			}
		})
	}
}
