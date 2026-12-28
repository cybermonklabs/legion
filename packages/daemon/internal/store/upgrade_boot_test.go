package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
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
		{name: "a status no check at all explains", result: precheckWith(UpgradeUnknown),
			pending: []int64{first - 1, first}, stops: true},
		{name: "a status every check denies", result: precheckWith(UpgradeRefused, clean,
			UpgradeCheck{Name: CheckObsoleteHolds, Status: CheckAlreadyApplied}), pending: []int64{first - 1, first}, stops: true},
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

func namesToken(text, token string) bool {
	return regexp.MustCompile(`(^|[^0-9A-Za-z_-])` + regexp.QuoteMeta(token) + `($|[^0-9A-Za-z_-])`).MatchString(text)
}

// The refusal an operator reads names the precheck's status, its error code, every finding with
// the projects a writer census finding names, and where the boot stopped: the version whose own
// transaction refused with the versions the boot applied before it, or the pre-check, which names
// no version but its findings'.
func TestTheBootsRefusalNamesThePrecheckAndNothingElse(t *testing.T) {
	t.Parallel()
	code := PrecheckErrorWriterUnknown
	const refusing, lastApplied, firstApplied, findingVersion = 20261225235259, 20261225235258, 20261223125516, 20261225235305
	inside := &UpgradeRefusedError{Version: refusing, Applied: 2, LastApplied: lastApplied,
		AppliedVersions: []int64{firstApplied, lastApplied}, Result: UpgradePrecheck{
			Status: UpgradeRefused,
			Error:  &code,
			Checks: []UpgradeCheck{{Name: CheckWriterCensus, Status: UpgradeRefused}},
			Findings: []UpgradeFinding{{Migration: findingVersion, Condition: "claims_suspended_by_operator",
				Rows: 5, Issues: []string{"LEGION-1", "LEGION-2"}, Projects: []string{"OTHER"}}},
		}}
	none := &UpgradeRefusedError{Version: refusing, AppliedVersions: []int64{}, Result: UpgradePrecheck{Status: UpgradeRefused}}
	before := &UpgradeRefusedError{AppliedVersions: []int64{}, Result: UpgradePrecheck{Status: UpgradeUnknown}}

	for _, tc := range []struct {
		name   string
		text   string
		named  []string
		absent []string
	}{
		{name: "inside a version's transaction", text: inside.Error(), named: []string{UpgradeRefused, code,
			strconv.Itoa(refusing), "2", strconv.Itoa(firstApplied), strconv.Itoa(lastApplied), strconv.Itoa(findingVersion),
			"claims_suspended_by_operator", "5", "LEGION-1", "LEGION-2", "OTHER"}},
		{name: "inside a version's transaction before any applied", text: none.Error(), named: []string{UpgradeRefused, strconv.Itoa(refusing)},
			absent: []string{strconv.Itoa(firstApplied), strconv.Itoa(lastApplied), strconv.Itoa(findingVersion)}},
		{name: "before the first migration", text: before.Error(), named: []string{UpgradeUnknown},
			absent: []string{strconv.Itoa(refusing), strconv.Itoa(firstApplied), strconv.Itoa(lastApplied)}},
	} {
		for _, named := range tc.named {
			if !namesToken(tc.text, named) {
				t.Errorf("the refusal %s, %q, does not name %q", tc.name, tc.text, named)
			}
		}
		for _, absent := range tc.absent {
			if namesToken(tc.text, absent) {
				t.Errorf("the refusal %s, %q, names %q, a version it did not reach", tc.name, tc.text, absent)
			}
		}
		if strings.Contains(tc.text, "dsn") || strings.Contains(tc.text, "postgres") {
			t.Errorf("the refusal %s, %q, names a connection setting", tc.name, tc.text)
		}
	}

	t.Run("after the boot applied a version that carries no way back", func(t *testing.T) {
		t.Parallel()
		const messages = 20261224023049
		ctx := testwait.Context(t)
		st, err := Open(ctx, emptyDatabase(t))
		if err != nil {
			t.Fatalf("open the store before %d: %v", messages, err)
		}
		t.Cleanup(st.Close)
		migrateThrough(t, st, messages-1)
		execAll(t, st, bootIssueSeed)
		settleWithNoConversion(t, st)
		writer := openTransaction(t, ctx, st, "a late writer of a stopped claim", stoppedClaimSeed("operator"))
		done := bootInBackground(ctx, st)
		testwait.Eventually(t, "the boot to wait for the writer's lock on claims", func() bool {
			return waitingOn(t, st, "claims") > 0
		})
		if err := writer.Commit(ctx); err != nil {
			t.Fatalf("commit the writer's claim: %v", err)
		}

		refused := refusalOf(t, testwait.Receive(t, "the boot's migration to answer", done), "after the boot applied versions")

		if refused.Version == 0 || !slices.Contains(refused.AppliedVersions, messages) {
			t.Fatalf("the boot refused in version %d after it applied %v; want a refusal inside a version's transaction after it applied %d",
				refused.Version, refused.AppliedVersions, messages)
		}
		step, planned := stepOf(refused.Rollback, messages)
		if !planned || step.Action != RollbackStanding {
			t.Errorf("the refusal's rollback names %d as %+v (planned %t); want it standing", messages, step, planned)
		}
		text := refused.Error()
		if migration := embeddedMigrationName(t, messages); !namedWithAction(text, migration, RollbackStanding) {
			t.Errorf("the refusal %q does not name %s as %s", text, migration, RollbackStanding)
		}
		if strings.Contains(strings.ToLower(text), "restore") {
			t.Errorf("the refusal %q names a restore, which the header of %d does not ask for", text, messages)
		}
	})
}

// A refusal on a store that records a version this build does not embed names that version as
// unknown in its rollback to 6ca8f1c4, newest first, since it was recorded last. A refusal on a
// store that does not record every version of 6ca8f1c4, and that no conversion is in play for,
// names no rollback target and no step.
func TestARefusalNamesTheRollbackTheStoreItReadsAdmits(t *testing.T) {
	t.Parallel()
	t.Run("a recorded version this build does not embed", func(t *testing.T) {
		t.Parallel()
		st, _ := lossyBootStore(t)
		execAll(t, st, stoppedClaimSeed("operator"),
			`insert into schema_version (version) values (`+strconv.FormatInt(emergencyPortVersion, 10)+`)`)

		applied, err := st.MigrateForBoot(t.Context(), bootPrecheckProject)

		refused := refusalOf(t, bootOutcome{applied: applied, err: err}, "of a store that records a version this build does not embed")
		if refused.RollbackTarget != RollbackTo6ca8f1c4 || len(refused.Rollback) == 0 {
			t.Fatalf("the refusal names the rollback target %q with %v; want %q with steps", refused.RollbackTarget, plannedOf(refused.Rollback), RollbackTo6ca8f1c4)
		}
		if first := refused.Rollback[0]; first.Version != emergencyPortVersion || first.Action != RollbackUnknown || first.Migration != "" {
			t.Errorf("the refusal's rollback begins with %+v; want %d unknown, with no migration", first, emergencyPortVersion)
		}
		if text := refused.Error(); !namedWithAction(text, strconv.FormatInt(emergencyPortVersion, 10), RollbackUnknown) {
			t.Errorf("the refusal %q does not name %d as %s", text, emergencyPortVersion, RollbackUnknown)
		}
	})
	t.Run("a store that does not record every version of 6ca8f1c4", func(t *testing.T) {
		t.Parallel()
		last := slices.Max(embeddedVersionsBelow(t, firstVersionAbove6ca8f1c4))
		st, err := Open(t.Context(), emptyDatabase(t))
		if err != nil {
			t.Fatalf("open the store before %d: %v", last, err)
		}
		t.Cleanup(st.Close)
		migrateThrough(t, st, int(last)-1)
		execAll(t, st, bootIssueSeed, stoppedClaimSeed("operator"))
		settleWithNoConversion(t, st)

		applied, err := st.MigrateForBoot(t.Context(), bootPrecheckProject)

		refused := refusalOf(t, bootOutcome{applied: applied, err: err}, "of a store that lacks a version of 6ca8f1c4")
		if refused.RollbackTarget != "" || refused.Rollback == nil || len(refused.Rollback) != 0 {
			t.Errorf("the refusal names the rollback target %q with %#v; want none and an empty list", refused.RollbackTarget, refused.Rollback)
		}
	})
}

const bootIssueSeed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
	values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'implementing', 1, 'in_progress', 'A', 1, 1)`

func lossyBootStore(t *testing.T) (*Store, string) {
	t.Helper()
	dsn := emptyDatabase(t)
	st, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store of the release before the lossy migrations: %v", err)
	}
	t.Cleanup(st.Close)
	migrateThrough(t, st, idleReleaseRemovedVersion-1)
	execAll(t, st, bootIssueSeed)
	return st, dsn
}

func settledBootStore(t *testing.T) (*Store, string) {
	t.Helper()
	st, dsn := lossyBootStore(t)
	settleWithNoConversion(t, st)
	return st, dsn
}

func settleWithNoConversion(t *testing.T, st *Store) {
	t.Helper()
	execAll(t, st, upgradeRepairMigration(t).SQL, fmt.Sprintf(`insert into upgrade_cutover (state, recorded_versions, admission_contract)
		values ('native', '{}'::bigint[], '%s')`, pg.LeaderAdmissionContract))
}

const stoppedClaimToken = "legion-legion-legion-1-implementer"

func stoppedClaimSeed(suspendedBy string) string {
	return `insert into claims (token, project, tree, issue, role, generation, state, suspended_by,
		session, session_file, locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('` + stoppedClaimToken + `', 'legion', 'LEGION-1', 'LEGION-1', 'implementer', 1, 'suspended', '` + suspendedBy + `',
			'ses_one', 'ses_one.jsonl', jsonb_build_object('runtime', 'tmux', 'claim', '` + stoppedClaimToken + `',
			'incarnation', '1:2'), 0, 0, 0, 0)`
}

func keptPhaseTaskSeed() []string {
	return []string{stoppedClaimSeed("project_release"),
		`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, phase)
			values ('` + stoppedClaimToken + `', 'delivery-LEGION-1', 'a', now(), 'implementing')`}
}

func schemaVersionRows(t *testing.T, st *Store) []string {
	t.Helper()
	return rowsAsText(t, st, "select version::text as recorded from schema_version order by version")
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
	execAll(t, st, stoppedClaimSeed("operator"))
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
	st, _ := settledBootStore(t)
	execAll(t, st, stoppedClaimSeed("operator"))
	recorded, shape := schemaVersionRows(t, st), schemaShape(t, st)

	applied, err := st.MigrateForBoot(t.Context(), bootPrecheckProject)

	var refused *UpgradeRefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("the boot's migration of a store holding a stopped claim applied %d, %v; want an *UpgradeRefusedError", applied, err)
	}
	if applied != 0 || refused.Version != 0 || refused.Applied != 0 || refused.LastApplied != 0 || refused.AppliedVersions == nil || len(refused.AppliedVersions) != 0 {
		t.Errorf("the refused boot applied %d migrations and its refusal names version %d after %d applied, %v, the last %d; want the pre-check, with an empty list applied",
			applied, refused.Version, refused.Applied, refused.AppliedVersions, refused.LastApplied)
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

const lockWaiters = `select count(*) from pg_locks l join pg_class c on c.oid = l.relation
	where not l.granted and c.relname = $1`

func waitingOn(t *testing.T, st *Store, relation string) int {
	t.Helper()
	var waiting int
	if err := st.Pool().QueryRow(context.Background(), lockWaiters, relation).Scan(&waiting); err != nil {
		t.Fatalf("count the sessions waiting for a lock on %s: %v", relation, err)
	}
	return waiting
}

func waitingOnAnAdvisoryLock(t *testing.T, st *Store) int {
	t.Helper()
	var waiting int
	if err := st.Pool().QueryRow(context.Background(),
		`select count(*) from pg_locks where locktype = 'advisory' and not granted`).Scan(&waiting); err != nil {
		t.Fatalf("count the sessions waiting for an advisory lock: %v", err)
	}
	return waiting
}

type bootOutcome struct {
	applied int
	err     error
}

func bootInBackground(ctx context.Context, st *Store) <-chan bootOutcome {
	done := make(chan bootOutcome, 1)
	go func() {
		applied, err := st.MigrateForBoot(ctx, bootPrecheckProject)
		done <- bootOutcome{applied: applied, err: err}
	}()
	return done
}

func openTransaction(t *testing.T, ctx context.Context, st *Store, name string, statements ...string) pgx.Tx {
	t.Helper()
	tx, err := sessionOn(t, st.Pool().Config().ConnConfig, name).Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction of %s: %v", name, err)
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	return tx
}

func refusalOf(t *testing.T, ended bootOutcome, what string) *UpgradeRefusedError {
	t.Helper()
	var refused *UpgradeRefusedError
	if !errors.As(ended.err, &refused) {
		t.Fatalf("the boot's migration %s applied %d, %v; want an *UpgradeRefusedError", what, ended.applied, ended.err)
	}
	if refused.Applied != ended.applied {
		t.Fatalf("the refusal %s names %d versions applied; the boot answered %d", what, refused.Applied, ended.applied)
	}
	return refused
}

func embeddedVersionAfter(t *testing.T, version int) int64 {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version > version })
	if at < 0 {
		t.Fatalf("no embedded migration follows %d", version)
	}
	return int64(all[at].Version)
}

// A writer that commits between the read-only pre-check and the first guarded version's own
// transaction is not lost: that transaction's share locks hold it back, and its recheck reads the
// refusing classes of every version still pending, so it refuses with nothing applied while the
// stop the writer recorded still stands. That holds for a suspension that kept its phase task too,
// whose class names the migration that drops why the claim was stopped. The control is the same
// writer rolling back, after which the migration runs to the end.
func TestAWriteThatLandsAfterThePreCheckIsCaughtInsideTheVersionsTransaction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		seed      []string
		commits   bool
		condition string
		stopped   string
	}{
		{name: "an operator's suspension committed", seed: []string{stoppedClaimSeed("operator")}, commits: true,
			condition: "claim.suspended.operator", stopped: "operator"},
		{name: "a project release's suspension with a kept phase task committed", seed: keptPhaseTaskSeed(), commits: true,
			condition: "claim.suspended.kept_phase_task", stopped: "project_release"},
		{name: "an operator's suspension rolled back", seed: []string{stoppedClaimSeed("operator")}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			st, _ := settledBootStore(t)
			before := schemaVersionRows(t, st)
			first := embeddedVersionAfter(t, idleReleaseRemovedVersion-1)
			tx := openTransaction(t, ctx, st, "a late writer of a stopped claim", row.seed...)

			done := bootInBackground(ctx, st)
			testwait.Eventually(t, "the migration to wait for the writer's lock on claims", func() bool {
				return waitingOn(t, st, "claims") > 0
			})
			if row.commits {
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the writer's claim: %v", err)
				}
			} else if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("roll the writer's claim back: %v", err)
			}
			ended := testwait.Receive(t, "the boot's migration to answer", done)

			if !row.commits {
				if ended.err != nil || ended.applied == 0 {
					t.Fatalf("the boot's migration over a write that rolled back applied %d, %v; want every pending migration",
						ended.applied, ended.err)
				}
				return
			}
			refused := refusalOf(t, ended, "over a write that landed after the pre-check")
			if refused.Version != first || refused.Applied != 0 || refused.LastApplied != 0 || len(refused.AppliedVersions) != 0 {
				t.Fatalf("the refusal %q came in version %d after %d applied, %v, the last %d; want version %d, the first pending, with none applied",
					refused.Error(), refused.Version, refused.Applied, refused.AppliedVersions, refused.LastApplied, first)
			}
			lost := upgradeClassCases()[row.condition].version
			if found := findingsOfClass(refused.Result, lost, row.condition); len(found) != 1 ||
				!slices.Equal(found[0].Issues, []string{"LEGION-1"}) {
				t.Fatalf("the refusal %q names %+v under %s of migration %d; want one finding over LEGION-1",
					refused.Error(), found, row.condition, lost)
			}
			if got := schemaVersionRows(t, st); !slices.Equal(got, before) {
				t.Fatalf("after the refusal schema_version holds %d versions, newest %v; want the %d it held, newest %s",
					len(got), got[len(got)-1:], len(before), before[len(before)-1])
			}
			if got := rowsAsText(t, st, `select state || ' ' || suspended_by from claims where issue = 'LEGION-1'`); !slices.Equal(got, []string{"suspended " + row.stopped}) {
				t.Fatalf("the late claim stands %v after the refusal; want it suspended by %s", got, row.stopped)
			}
		})
	}
}

var refusedAfterOneVersion = map[int64]RollbackAction{
	20261225235258: RollbackWayBack,
	20261225210611: RollbackStanding,
	20261225205550: RollbackStanding,
	20261225183748: RollbackWayBack,
	20261225162633: RollbackStanding,
	20261225111443: RollbackStanding,
	20261225095322: RollbackWayBack,
	20261225065108: RollbackStanding,
	20261225052556: RollbackWayBack,
	20261225051501: RollbackWayBack,
	20261225041905: RollbackWayBack,
	20261225032803: RollbackStanding,
	20261224210017: RollbackWayBack,
	20261224173806: RollbackWayBack,
	20261224173145: RollbackWayBack,
	20261224171038: RollbackStanding,
	20261224115614: RollbackWayBack,
	20261224115613: RollbackWayBack,
	20261224115612: RollbackWayBack,
	20261224110445: RollbackWayBack,
	20261224080503: RollbackWayBack,
	20261224064840: RollbackWayBack,
	20261224055525: RollbackWayBack,
	20261224053600: RollbackWayBack,
	20261224034600: RollbackStanding,
	20261224031758: RollbackWayBack,
	20261224031757: RollbackStanding,
	20261224031636: RollbackWayBack,
	20261224023049: RollbackStanding,
	20261223231252: RollbackWayBack,
}

// A writer that lands after one guarded version committed is refused inside the next version's
// transaction, and the refusal names that version and the one version the boot applied before it,
// the versions the store records, newest first, and the rollback to 6ca8f1c4: each recorded
// version 6ca8f1c4 lacks, with its action. A second boot of the same store refuses before its
// first migration, applies nothing, and names the same recorded versions and the same rollback,
// which it reads from the store and not from what it applied.
func TestARefusalAfterAVersionCommittedNamesWhatTheBootAppliedAndASecondBootAppliesNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st, _ := settledBootStore(t)
	before := schemaVersionRows(t, st)
	first := embeddedVersionAfter(t, idleReleaseRemovedVersion-1)
	next := embeddedVersionAfter(t, int(first))

	reader := openTransaction(t, ctx, st, "a reader of pod_resumes", `lock table pod_resumes in access share mode`)
	done := bootInBackground(ctx, st)
	testwait.Eventually(t, "the first version's migration to wait for the reader of a table it drops", func() bool {
		return waitingOn(t, st, "pod_resumes") > 0
	})
	writer := openTransaction(t, ctx, st, "a late writer of a stopped claim")
	wrote := make(chan error, 1)
	go func() {
		_, err := writer.Exec(ctx, stoppedClaimSeed("operator"))
		wrote <- err
	}()
	testwait.Eventually(t, "the late writer to wait for the first version's lock on claims", func() bool {
		return waitingOn(t, st, "claims") > 0
	})
	if err := reader.Rollback(ctx); err != nil {
		t.Fatalf("end the reader of pod_resumes: %v", err)
	}
	if err := testwait.Receive(t, "the late write to land once the first version committed", wrote); err != nil {
		t.Fatalf("write the stopped claim: %v", err)
	}
	testwait.Eventually(t, "the next version's recheck to wait for the late writer", func() bool {
		return waitingOn(t, st, "claims") > 0
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the late writer's claim: %v", err)
	}

	refused := refusalOf(t, testwait.Receive(t, "the boot's migration to answer", done),
		"over a write that landed after one version committed")
	recorded := schemaVersionRows(t, st)
	firstText := strconv.FormatInt(first, 10)
	if want := append(slices.Clone(before), firstText); !slices.Equal(recorded, want) {
		t.Fatalf("schema_version holds %v after the refusal; want the versions it held and %s", recorded[len(before)-1:], firstText)
	}
	if refused.Version != next || refused.Applied != 1 || refused.LastApplied != first || !slices.Equal(refused.AppliedVersions, []int64{first}) {
		t.Fatalf("the refusal came in version %d after %d applied, %v, the last %d; want version %d after %d alone",
			refused.Version, refused.Applied, refused.AppliedVersions, refused.LastApplied, next, first)
	}
	text := refused.Error()
	for _, named := range []string{strconv.FormatInt(next, 10), firstText, "1"} {
		if !namesToken(text, named) {
			t.Errorf("the refusal %q does not name %s", text, named)
		}
	}
	if strings.Contains(text, "before any schema change") {
		t.Errorf("the refusal %q says no schema changed, after the boot applied %s", text, firstText)
	}
	held := versionsOf6ca8f1c4Read(t)
	assertTheRefusalNamesTheRecordedSetAndItsRollback(t, refused, st, held, refusedAfterOneVersion)

	again, err := st.MigrateForBoot(ctx, bootPrecheckProject)

	second := refusalOf(t, bootOutcome{applied: again, err: err}, "of the store the first boot left")
	if second.Version != 0 || second.Applied != 0 || second.LastApplied != 0 || len(second.AppliedVersions) != 0 {
		t.Fatalf("the second boot refused in version %d after %d applied, %v, the last %d; want the pre-check with none applied",
			second.Version, second.Applied, second.AppliedVersions, second.LastApplied)
	}
	if got := schemaVersionRows(t, st); !slices.Equal(got, recorded) {
		t.Fatalf("schema_version holds %v after the second boot; want %v", got[len(before)-1:], recorded[len(before)-1:])
	}
	assertTheRefusalNamesTheRecordedSetAndItsRollback(t, second, st, held, refusedAfterOneVersion)
	if !slices.Equal(second.Rollback, refused.Rollback) {
		t.Errorf("the second boot's rollback is %v; want the first boot's, %v", plannedOf(second.Rollback), plannedOf(refused.Rollback))
	}
}

func versionsInApplyOrder(t *testing.T, st *Store) []int64 {
	t.Helper()
	var versions []int64
	for _, recorded := range rowsAsText(t, st, "select version::text from schema_version order by applied_at, version") {
		version, err := strconv.ParseInt(recorded, 10, 64)
		if err != nil {
			t.Fatalf("read the recorded version %q: %v", recorded, err)
		}
		versions = append(versions, version)
	}
	return versions
}

func versionsOf6ca8f1c4Read(t *testing.T) []int64 {
	t.Helper()
	return recordedNewestFirst(t, storeBefore(t, firstVersionAbove6ca8f1c4-1))
}

func namedWithAction(text, named string, action RollbackAction) bool {
	at := regexp.MustCompile(`(^|[^0-9A-Za-z_-])` + regexp.QuoteMeta(named) + `($|[^0-9A-Za-z_-])`).FindStringIndex(text)
	if at == nil {
		return false
	}
	entry := text[at[1]:]
	if next := fourteenDigits.FindStringIndex(entry); next != nil {
		entry = entry[:next[0]]
	}
	return namesToken(entry, string(action))
}

func stepName(step RollbackStep) string {
	if step.Migration == "" {
		return strconv.FormatInt(step.Version, 10)
	}
	return step.Migration
}

func assertTheRefusalNamesTheRecordedSetAndItsRollback(t *testing.T, refused *UpgradeRefusedError, st *Store, held []int64,
	actions map[int64]RollbackAction) {
	t.Helper()
	recorded := recordedNewestFirst(t, st)
	if !slices.Equal(refused.RecordedVersions, recorded) {
		t.Errorf("the refusal names %d recorded versions, %v; schema_version records %d, newest first %v",
			len(refused.RecordedVersions), refused.RecordedVersions, len(recorded), recorded)
	}
	text := refused.Error()
	if !namesToken(text, strconv.Itoa(len(recorded))) {
		t.Errorf("the refusal %q does not name %d, the number of versions schema_version records", text, len(recorded))
	}
	if refused.RollbackTarget != RollbackTo6ca8f1c4 {
		t.Errorf("the refusal names the rollback target %q; want %q, whose every version the store records", refused.RollbackTarget, RollbackTo6ca8f1c4)
	}
	want := slices.DeleteFunc(slices.Clone(recorded), func(version int64) bool { return slices.Contains(held, version) })
	var got []int64
	for _, step := range refused.Rollback {
		got = append(got, step.Version)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the refusal's rollback takes back %v; the store records, newest first, %v beyond the versions of 6ca8f1c4", got, want)
	}
	if len(refused.Rollback) != len(actions) {
		t.Errorf("the refusal's rollback has %d steps; this case expects %d", len(refused.Rollback), len(actions))
	}
	for _, step := range refused.Rollback {
		if action, expected := actions[step.Version]; !expected || step.Action != action {
			t.Errorf("the refusal's rollback names %d %s; want %q", step.Version, step.Action, action)
		}
		if !namedWithAction(text, stepName(step), step.Action) {
			t.Errorf("the refusal %q does not name %s as %s", text, stepName(step), step.Action)
		}
	}
	if strings.Contains(strings.ToLower(text), "restore") {
		t.Errorf("the refusal %q names a restore, which no header of a version it takes back asks for", text)
	}
}

var fourteenDigits = regexp.MustCompile(`\b[0-9]{14}\b`)

// On a store that recorded a later migration early, and that no conversion is in play for, a
// refusal inside a version's transaction names the versions this boot committed, in the order it
// applied them, and the last of them. It counts the versions the store records, and takes back
// each recorded version 6ca8f1c4 lacks, newest applied first, the early version among them; it
// names no other version but the one it refused in and its findings'. The remedy the refusal names
// runs on what the boot left: the way back of each step that has one, newest first, takes the store
// back to the versions of 6ca8f1c4 and the versions the refusal names as standing.
func TestARefusalOnAStoreThatRecordedALaterVersionEarlyNamesTheVersionsThisBootApplied(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st, err := Open(ctx, earlySerialDatabase(t))
	if err != nil {
		t.Fatalf("open the store that recorded the serial migration early: %v", err)
	}
	t.Cleanup(st.Close)
	execAll(t, st, bootIssueSeed)
	settleWithNoConversion(t, st)
	before := versionsInApplyOrder(t, st)
	if !slices.Contains(before, earlySerialVersion) || slices.Max(before) != earlySerialVersion {
		t.Fatalf("before the boot the store records %v; want %d as its newest version, recorded early", before[len(before)-1:], earlySerialVersion)
	}
	held := versionsOf6ca8f1c4Read(t)
	writer := openTransaction(t, ctx, st, "a late writer of a stopped claim", stoppedClaimSeed("operator"))

	done := bootInBackground(ctx, st)
	testwait.Eventually(t, "the migration to wait for the writer's lock on claims", func() bool {
		return waitingOn(t, st, "claims") > 0
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer's claim: %v", err)
	}
	refused := refusalOf(t, testwait.Receive(t, "the boot's migration to answer", done),
		"of a store that recorded a later version early, over a write that landed after the pre-check")

	after := versionsInApplyOrder(t, st)
	added := slices.DeleteFunc(slices.Clone(after), func(version int64) bool { return slices.Contains(before, version) })
	if len(added) == 0 || refused.Version == 0 {
		t.Fatalf("the boot refused in version %d and added %v to schema_version; want a refusal inside a version's transaction after the boot applied versions",
			refused.Version, added)
	}
	if !slices.Equal(refused.AppliedVersions, added) || refused.Applied != len(added) || refused.LastApplied != added[len(added)-1] {
		t.Errorf("the refusal names %d applied, %v, the last %d; schema_version gained %v in that order, so want %d applied and the last %d",
			refused.Applied, refused.AppliedVersions, refused.LastApplied, added, len(added), added[len(added)-1])
	}
	actions := map[int64]RollbackAction{}
	for _, planned := range earlySerialRollback {
		if slices.Contains(after, planned.version) {
			actions[planned.version] = planned.action
		}
	}
	assertTheRefusalNamesTheRecordedSetAndItsRollback(t, refused, st, held, actions)

	text := refused.Error()
	var named []int64
	for _, match := range fourteenDigits.FindAllString(text, -1) {
		version, err := strconv.ParseInt(match, 10, 64)
		if err != nil {
			t.Fatalf("read the version %q the refusal names: %v", match, err)
		}
		named = append(named, version)
	}
	reached := append([]int64{refused.Version}, added...)
	for _, version := range reached {
		if !slices.Contains(named, version) {
			t.Errorf("the refusal %q does not name %d, the version it refused in or one this boot applied", text, version)
		}
	}
	for _, finding := range refused.Result.Findings {
		reached = append(reached, finding.Migration)
	}
	for _, step := range refused.Rollback {
		reached = append(reached, step.Version)
	}
	for _, version := range named {
		if !slices.Contains(reached, version) {
			t.Errorf("the refusal %q names %d, which this boot neither applied nor refused in, and no finding or rollback step names", text, version)
		}
	}

	want := slices.Clone(held)
	for _, step := range refused.Rollback {
		switch step.Action {
		case RollbackStanding:
			want = append(want, step.Version)
		case RollbackWayBack:
			block, err := migrations.WayBack(int(step.Version))
			if err != nil || block != step.WayBack {
				t.Fatalf("the rollback takes %s back with %q; its header's way back is %q (%v)", step.Migration, step.WayBack, block, err)
			}
			execAll(t, st, block)
		default:
			t.Fatalf("the rollback names %s %s, which no way back takes back", stepName(step), step.Action)
		}
	}
	if got := slices.Sorted(slices.Values(versionsInApplyOrder(t, st))); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("after the rollback's ways back schema_version holds %d versions; want the %d of 6ca8f1c4 and the standing versions, %d in all",
			len(got), len(held), len(want))
	}
}

const foreignWriterAnswer = 10 * time.Second

// A late writer beside a live daemon of another project does not hold the version's transaction
// back: the recheck runs the writer census, which takes no table lock, before its share locks, so
// the boot refuses at once and names that project. The control is the same writer with no other
// daemon: the recheck waits for it and then reads its row.
func TestALateWriterBesideAnotherProjectsDaemonIsRefusedWithoutAWait(t *testing.T) {
	t.Parallel()
	if foreignWriterAnswer >= recheckLockTimeout {
		t.Fatalf("this test waits %s for the census, no less than the recheck's lock bound %s, so it cannot tell the census from a lock timeout",
			foreignWriterAnswer, recheckLockTimeout)
	}
	for _, row := range []struct {
		name    string
		foreign bool
	}{
		{name: "another project's daemon holds its key", foreign: true},
		{name: "no other daemon"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			st, _ := settledBootStore(t)
			gate := openTransaction(t, ctx, st, "a holder of the migration lock")
			if err := pg.TakeLock(ctx, gate, pg.KeyMigrate); err != nil {
				t.Fatalf("take the migration lock: %v", err)
			}
			done := bootInBackground(ctx, st)
			testwait.Eventually(t, "the first version's transaction to wait for the migration lock", func() bool {
				return waitingOnAnAdvisoryLock(t, st) > 0
			})
			writer := openTransaction(t, ctx, st, "a late writer of a stopped claim", stoppedClaimSeed("operator"))
			if row.foreign {
				holdOf(t, st, censusOther, 31, "other.example")
			}
			if err := gate.Rollback(ctx); err != nil {
				t.Fatalf("let the migration lock go: %v", err)
			}

			if row.foreign {
				refused := refusalOf(t, testwait.ReceiveWithin(t, foreignWriterAnswer, "the boot's migration to answer",
					"the recheck waited for the writer instead of reading the census first", done),
					"beside another project's daemon")
				if found := censusFindings(t, refused.Result); len(found) != 1 || !slices.Equal(found[0].Projects, []string{censusOther}) {
					t.Fatalf("the refusal %q names %+v from the census; want %s's hold", refused.Error(), found, censusOther)
				}
				if refused.Version == 0 {
					t.Fatalf("the refusal %q came from the pre-check; want the version's own transaction", refused.Error())
				}
				return
			}
			testwait.Eventually(t, "the recheck to wait for the writer's lock on claims", func() bool {
				return waitingOn(t, st, "claims") > 0
			})
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("commit the writer's claim: %v", err)
			}
			refused := refusalOf(t, testwait.Receive(t, "the boot's migration to answer", done), "after the writer committed")
			if found := findingsOfClass(refused.Result, versionSuspensionRemoved, "claim.suspended.operator"); len(found) != 1 {
				t.Fatalf("the refusal %q names %+v for the operator's suspension; want one finding", refused.Error(), found)
			}
		})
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
				execAll(t, st, stoppedClaimSeed("operator"))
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
			if _, err := tx.Exec(ctx, stoppedClaimSeed("operator")); err != nil {
				t.Fatalf("insert the stopped claim the writer holds uncommitted: %v", err)
			}
			st := bootingStore(t, dsn, row.project)

			done := conversionInBackground(ctx, st, row.project, capturingSteps(&stepLog{}))
			testwait.Eventually(t, "the conversion to wait for the writer's lock on claims", func() bool {
				return waitingOn(t, seed, "claims") > 0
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
