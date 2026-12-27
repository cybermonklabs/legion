package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const precheckProject = "PROOF"

func precheckRead(t *testing.T, st *Store, project string) UpgradePrecheck {
	t.Helper()
	ctx := t.Context()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the precheck's read-only transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return PrecheckUpgrade(ctx, tx, project)
}

func storeBefore(t *testing.T, version int) *Store {
	t.Helper()
	st := emptyStore(t)
	if _, err := st.migrate(t.Context(), migrationsThrough(t, version)); err != nil {
		t.Fatalf("migrate to the schema before version %d: %v", version, err)
	}
	return st
}

func recordBoot(t *testing.T, st *Store, project string) {
	t.Helper()
	execAll(t, st, `insert into daemon_boot (project, started_at) values ('`+project+`', now())`)
}

func checkStatus(t *testing.T, precheck UpgradePrecheck, name string) UpgradeCheck {
	t.Helper()
	at := slices.IndexFunc(precheck.Checks, func(check UpgradeCheck) bool { return check.Name == name })
	if at < 0 {
		t.Fatalf("the precheck reports no check named %s: %+v", name, precheck.Checks)
	}
	return precheck.Checks[at]
}

var lossySuspensionMigrations = []string{"idle_release_removed", "suspension_removed", "backstop_wakes_removed",
	"claim_suspension_removed"}

func expectedSuspensionVersions(t *testing.T) []int64 {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var versions []int64
	for _, lossy := range lossySuspensionMigrations {
		at := slices.IndexFunc(all, func(migration migrations.Migration) bool {
			_, name, _ := strings.Cut(strings.TrimSuffix(migration.Name, ".up.sql"), "_")
			return name == lossy
		})
		if at < 0 {
			t.Fatalf("no embedded migration is %s", lossy)
		}
		versions = append(versions, int64(all[at].Version))
	}
	for _, class := range coldPathSuspensionClasses(t) {
		if class.stops {
			versions = append(versions, class.named...)
		}
	}
	slices.Sort(versions)
	return slices.Compact(versions)
}

// The precheck of a clean store prints the contract's keys in order, with their types. The
// suspension versions are the four lossy migrations the published release carries and each
// migration the cold upgrade path names for a class that stops the upgrade. The reported classes
// are the cold path's suspension classes, each at every migration a case of it shows rewriting its
// rows, in order of migration and then of the cold path's report, a class that stops the upgrade
// with its out-of-workflow note alone and every other class with both of its notes.
func TestAPrecheckOfACleanStoreBeforeTheObsoleteHoldsMigrationPrintsTheContract(t *testing.T) {
	t.Parallel()
	st := storeBefore(t, obsoleteHoldsVersion-1)
	recordBoot(t, st, precheckProject)
	cases := upgradeClassCases()
	type reportedClass struct {
		coldPathClass
		version int64
	}
	var classes []reportedClass
	for _, class := range coldPathSuspensionClasses(t) {
		covered := false
		for label, tc := range cases {
			if tc.condition(label) == class.name {
				classes = append(classes, reportedClass{coldPathClass: class, version: tc.version})
				covered = true
			}
		}
		if !covered {
			t.Fatalf("the cold path's class %s has no case to show which migration rewrites its rows", class.name)
		}
	}
	slices.SortFunc(classes, func(a, b reportedClass) int {
		return cmp.Or(cmp.Compare(a.version, b.version), cmp.Compare(a.order, b.order))
	})
	var versions, reported []string
	for _, version := range expectedSuspensionVersions(t) {
		versions = append(versions, fmt.Sprintf(`{"migration":%d,"applied":false,"history":"not_applied"}`, version))
	}
	for _, class := range classes {
		note := func(out bool) string {
			return fmt.Sprintf(`{"migration":%d,"condition":"%s","rows":0,"issues":[],"out_of_workflow":%t}`,
				class.version, class.name, out)
		}
		if !class.stops {
			reported = append(reported, note(false))
		}
		reported = append(reported, note(true))
	}

	printed, err := json.Marshal(precheckRead(t, st, precheckProject))
	if err != nil {
		t.Fatalf("marshal the precheck: %v", err)
	}
	want := `{"status":"clean","checks":[{"name":"writer_census","status":"clean"},{"name":"legacy_agent_waits","status":"already_applied"},{"name":"obsolete_holds","status":"clean"},{"name":"suspension_preservation","status":"clean"}],"findings":[],"error":null,` +
		`"suspension_versions":[` + strings.Join(versions, ",") + `],` +
		`"reported":[` + strings.Join(reported, ",") + `]}`
	if string(printed) != want {
		t.Fatalf("the precheck of a clean store prints\n%s\nwant\n%s", printed, want)
	}
}

func TestAPrecheckOfAStoreWithNoMigrationsIsUninitialized(t *testing.T) {
	t.Parallel()
	precheck := precheckRead(t, emptyStore(t), precheckProject)

	if precheck.Status != UpgradeUnknown || precheck.Error == nil || *precheck.Error != PrecheckErrorSchema {
		t.Fatalf("the precheck of a store with no schema_version is %q with error %v; want %q and %q",
			precheck.Status, precheck.Error, UpgradeUnknown, PrecheckErrorSchema)
	}
	for _, check := range precheck.Checks {
		if check.Status != CheckUninitialized || check.Code() != PrecheckErrorSchema {
			t.Fatalf("the check %s of a store with no schema_version is %q with code %q; want %q and %q",
				check.Name, check.Status, check.Code(), CheckUninitialized, PrecheckErrorSchema)
		}
	}
	if len(precheck.Checks) != 4 || len(precheck.Findings) != 0 || len(precheck.SuspensionVersions) != 0 {
		t.Fatalf("the precheck of a store with no schema_version holds %d checks, %d findings and %d suspension versions; want four, none and none",
			len(precheck.Checks), len(precheck.Findings), len(precheck.SuspensionVersions))
	}
}

func TestEveryGuardedVersionIsAnEmbeddedMigration(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	guarded := UpgradeGuardedVersions()
	if len(guarded) == 0 || !slices.IsSorted(guarded) || len(slices.Compact(slices.Clone(guarded))) != len(guarded) {
		t.Fatalf("the guarded versions %v are not a list of ascending and distinct versions", guarded)
	}
	for _, version := range guarded {
		if !slices.ContainsFunc(all, func(migration migrations.Migration) bool { return int64(migration.Version) == version }) {
			t.Fatalf("the precheck guards version %d, which no embedded migration has", version)
		}
	}
	if versions := UpgradeCheckVersions(CheckWriterCensus); versions != nil {
		t.Fatalf("the writer census guards %v; want no version", versions)
	}
	if versions := UpgradeCheckVersions("no such check"); versions != nil {
		t.Fatalf("a check no precheck runs guards %v; want no version", versions)
	}
}

func failedStatement(t *testing.T, ctx context.Context, conn *pgx.Conn, statements ...string) error {
	t.Helper()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction to fail in: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	t.Fatalf("the server ran %q with no error, so this case reads nothing", statements)
	return nil
}

// Each failure the precheck can meet reads as its class alone: a real server's error, a real dial
// and a real deadline each map to the code the contract gives that class, and anything of no named
// class to the caller's fallback.
func TestThePrecheckErrorCodeNamesOnlyTheClassOfAFailure(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := emptyStore(t)
	config := st.Pool().Config().ConnConfig
	execAll(t, st, `create table precheck_read (id int)`)
	role := fmt.Sprintf("precheck_reader_%d", rand.Uint64())
	execAll(t, st, "create role "+role+" login password 'fixture-password'")
	t.Cleanup(func() {
		done, cancel := testwait.TeardownContext(t)
		defer cancel()
		if _, err := st.Pool().Exec(done, "drop role "+role); err != nil {
			t.Errorf("drop the role %s: %v", role, err)
		}
	})
	as := func(user, password, database string) (*pgx.Conn, error) {
		connecting := config.Copy()
		connecting.User, connecting.Password, connecting.Database = user, password, database
		return pgx.ConnectConfig(ctx, connecting)
	}
	reader, err := as(role, "fixture-password", config.Database)
	if err != nil {
		t.Fatalf("control: the role %s with its own password does not log in: %v", role, err)
	}
	unreadable := failedStatement(t, ctx, reader, `select * from precheck_read`)
	_ = reader.Close(ctx)
	execAll(t, st, "alter role "+role+" nologin")
	_, refusedLogin := as(role, "fixture-password", config.Database)
	_, noDatabase := as(config.User, config.Password, "precheck_no_such_database")
	statements := sessionOn(t, config, "a session whose statements fail")
	holder, err := sessionOn(t, config, "a holder of precheck_read").Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock holder's transaction: %v", err)
	}
	if _, err := holder.Exec(ctx, `lock table precheck_read in access exclusive mode`); err != nil {
		t.Fatalf("lock precheck_read: %v", err)
	}
	lockWait := failedStatement(t, ctx, statements, `set local lock_timeout = '50ms'`, `lock table precheck_read in share mode`)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let precheck_read go: %v", err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	_, pastDeadline := sessionOn(t, config, "a session past its deadline").Exec(short, `select pg_sleep(5)`)
	cancel()
	dialed, err := pgx.ParseConfig("postgres://legion@127.0.0.1:1/legion?sslmode=disable")
	if err != nil {
		t.Fatalf("parse the address of a closed port: %v", err)
	}
	_, connect := pgconn.ConnectConfig(ctx, &dialed.Config)
	_, dial := net.Dial("tcp", "127.0.0.1:1")
	for _, read := range []error{unreadable, refusedLogin, noDatabase, lockWait, pastDeadline, connect, dial} {
		if read == nil {
			t.Fatalf("a failure this test needs did not happen: %v", []error{unreadable, refusedLogin, noDatabase, lockWait, pastDeadline, connect, dial})
		}
	}

	for _, tc := range []struct {
		name     string
		err      error
		fallback string
		want     string
	}{
		{name: "a read past its deadline", err: pastDeadline, fallback: PrecheckErrorQuery, want: PrecheckErrorTimeout},
		{name: "a statement past the server's statement bound", err: failedStatement(t, ctx, statements,
			`set local statement_timeout = '50ms'`, `select pg_sleep(5)`), fallback: PrecheckErrorQuery, want: PrecheckErrorTimeout},
		{name: "a lock past the server's lock bound", err: lockWait, fallback: PrecheckErrorQuery, want: PrecheckErrorTimeout},
		{name: "a table the role may not read", err: unreadable, fallback: PrecheckErrorQuery, want: PrecheckErrorPermission},
		{name: "a login the server refused", err: refusedLogin, fallback: PrecheckErrorConnect, want: PrecheckErrorPermission},
		{name: "a relation that is not there", err: fmt.Errorf("count the holds: %w",
			failedStatement(t, ctx, statements, `select * from precheck_no_such_relation`)), fallback: PrecheckErrorQuery, want: PrecheckErrorSchema},
		{name: "a column that is not there", err: failedStatement(t, ctx, statements, `select no_such_column from precheck_read`),
			fallback: PrecheckErrorQuery, want: PrecheckErrorSchema},
		{name: "a schema that is not there", err: failedStatement(t, ctx, statements, `create table precheck_no_such_schema.t (id int)`),
			fallback: PrecheckErrorQuery, want: PrecheckErrorSchema},
		{name: "a function that is not there", err: failedStatement(t, ctx, statements, `select precheck_no_such_function()`),
			fallback: PrecheckErrorQuery, want: PrecheckErrorSchema},
		{name: "a database that is not there", err: noDatabase, fallback: PrecheckErrorQuery, want: PrecheckErrorConnect},
		{name: "a connection nothing answered", err: fmt.Errorf("open a session: %w", connect), fallback: PrecheckErrorQuery, want: PrecheckErrorConnect},
		{name: "a dial that went nowhere", err: dial, fallback: PrecheckErrorQuery, want: PrecheckErrorConnect},
		{name: "a server error of no named class", err: failedStatement(t, ctx, statements, `select 1 / (select count(*) from precheck_read)`),
			fallback: PrecheckErrorQuery, want: PrecheckErrorQuery},
		{name: "an error of no class at all", err: errors.New("the rows did not scan"), fallback: PrecheckErrorQuery, want: PrecheckErrorQuery},
		{name: "no error at all", fallback: PrecheckErrorQuery, want: PrecheckErrorQuery},
	} {
		if got := UpgradePrecheckErrorCode(tc.err, tc.fallback); got != tc.want {
			t.Errorf("%s (%v) reads as %q; want %q", tc.name, tc.err, got, tc.want)
		}
	}
}
