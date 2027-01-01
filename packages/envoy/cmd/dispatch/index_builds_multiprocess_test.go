//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const firstIndexBuildVersion = 29991231000001

const thingsTable = `create table ib_things (id integer, kind integer);
insert into ib_things select i, i % 7 from generate_series(1, 1000) i;
create index ib_things_other on ib_things (id);
`

var thingsKind = markedIndexBuild("ib_things_kind", "ib_things (kind)")

const largeBuildOwedLine = "dispatch: recorded an index build on a large table as owed; the background job builds it"

const smallIndexBuildBudgetSetting = "DISPATCH_TEST_SMALL_INDEX_BUILD_BUDGET"

// Each replaces the 30 s default so its windows, B to 2B and a scan past 3B, fit well inside the
// case cap. Part (6)'s is the longer, for migrate's own work past the budget under CI's load;
// give-way's is the shorter, since its scan runs 3.5B.
const (
	stalledSmallBuildsBudget  = 12 * time.Second
	partialBuildGiveWayBudget = 6 * time.Second
)

func withSmallIndexBuildBudget(env map[string]string, budget time.Duration) map[string]string {
	env[smallIndexBuildBudgetSetting] = budget.String()
	return env
}

func indexBuildMigrations(t *testing.T, statements ...string) string {
	t.Helper()
	files := make(map[string]string, len(statements))
	for i, statement := range statements {
		files[fmt.Sprintf("%d_ib_%d.up.sql", firstIndexBuildVersion+i, i+1)] = statement
	}
	return extraMigrations(t, files)
}

func indexBuildVersion(n int) int64 { return int64(firstIndexBuildVersion + n - 1) }

type indexBuildRig struct {
	database *store.Store
	url      string
	base     map[string]string
}

func newIndexBuildRig(t *testing.T) indexBuildRig {
	t.Helper()
	database := storetest.Open(t)
	requireBootSearchIndexesReady(t, database, true, "on the test's clone")
	url := databaseURLOf(t, database)
	return indexBuildRig{database: database, url: url, base: migrateEnv(t, url)}
}

func (r indexBuildRig) env(dir string, bound int64) map[string]string {
	env := maps.Clone(r.base)
	env["DISPATCH_TEST_MIGRATIONS"] = dir
	if bound > 0 {
		env["DISPATCH_TEST_LARGE_TABLE_BYTES"] = fmt.Sprint(bound)
	}
	return env
}

func (r indexBuildRig) migrate(t *testing.T, env map[string]string) (int, string, time.Duration) {
	t.Helper()
	cmd := releaseCommand(t, env, "migrate")
	var output strings.Builder
	cmd.Stdout, cmd.Stderr = &output, &output
	started := time.Now()
	err := cmd.Run()
	took := time.Since(started)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, output.String(), took
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode(), output.String(), took
	}
	t.Fatalf("run migrate: %v\n%s", err, output.String())
	return -1, "", took
}

func (r indexBuildRig) mustMigrate(t *testing.T, env map[string]string) {
	t.Helper()
	if code, output, took := r.migrate(t, env); code != 0 {
		t.Fatalf("migrate exited %d after %s, want 0:\n%s", code, took, output)
	}
}

func requireMigrateRan(t *testing.T, code int, output string, took, least, most time.Duration) {
	t.Helper()
	t.Logf("migrate exited %d after %s:\n%s", code, took.Round(time.Millisecond), output)
	if code != 0 {
		t.Fatalf("migrate exited %d after %s; want 0", code, took.Round(time.Millisecond))
	}
	if took < least || took > most {
		t.Errorf("migrate exited after %s; want at least %s and at most %s after its start", took.Round(time.Millisecond), least, most)
	}
}

func jobProcessEnv(env map[string]string) dispatchOptions {
	env = maps.Clone(env)
	env["DISPATCH_ROLES"] = "worker"
	return dispatchOptions{Env: env, Without: []string{indexBuildJobOffSetting}, SigningKey: multiprocessSigningKey}
}

func noJobProcessEnv(env map[string]string) dispatchOptions {
	off := maps.Clone(env)
	off["DISPATCH_ROLES"] = "worker"
	off[indexBuildJobOffSetting] = "1"
	return dispatchOptions{Env: off, SigningKey: multiprocessSigningKey}
}

func stepOnProcessEnv(env map[string]string) dispatchOptions {
	on := maps.Clone(env)
	on["DISPATCH_MIGRATE_STEP"] = "on"
	return jobProcessEnv(on)
}

func holdOlderSnapshot(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `create table if not exists ib_anchor (k integer);
		insert into ib_anchor select 1 where not exists (select from ib_anchor)`); err != nil {
		t.Fatalf("make ib_anchor: %v", err)
	}
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the older snapshot's holder: %v", err)
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		conn.Close(context.Background())
		t.Fatalf("begin the older snapshot's transaction: %v", err)
	}
	var k int
	if err := tx.QueryRow(ctx, "select k from ib_anchor").Scan(&k); err != nil {
		conn.Close(context.Background())
		t.Fatalf("take the older snapshot: %v", err)
	}
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		_ = tx.Rollback(context.Background())
		conn.Close(context.Background())
	}
	t.Cleanup(release)
	return release
}

func holdGivenBackLock(t *testing.T, database *store.Store, table string) (pid uint32, givesBack, release func()) {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the holder of %s: %v", table, err)
	}
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		conn.Close(context.Background())
	}
	t.Cleanup(release)
	for _, statement := range []string{"begin", "savepoint a", "select from " + table + " limit 1"} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s on the holder of %s: %v", statement, table, err)
		}
	}
	givesBack = func() {
		t.Helper()
		if _, err := conn.Exec(ctx, "rollback to savepoint a"); err != nil {
			t.Fatalf("give the lock on %s back: %v", table, err)
		}
	}
	return conn.PgConn().PID(), givesBack, release
}

func holdABuildOf(t *testing.T, database *store.Store, table string) {
	t.Helper()
	holdWriterLock(t, database, table)
	ctx := testwait.Context(t)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the build of %s_held: %v", table, err)
	}
	if _, err := conn.Exec(ctx, "set statement_timeout = 0"); err != nil {
		t.Fatalf("lift the role's statement_timeout from the build of %s_held: %v", table, err)
	}
	pid := conn.PgConn().PID()
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(context.Background(), "create index concurrently "+table+"_held on "+table+" (k)")
		done <- err
	}()
	t.Cleanup(func() {
		if _, err := database.Pool.Exec(context.Background(), "select pg_cancel_backend($1)", pid); err != nil {
			t.Errorf("cancel the build of %s_held: %v", table, err)
		}
		testwait.Receive(t, "the cancelled build of "+table+"_held to return", done)
		conn.Close(context.Background())
	})
	waitForBuild(t, database, table+"_held")
}

func buildsOf(t *testing.T, database *store.Store, index string) []int32 {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `select pid from pg_stat_progress_create_index
		where index_relid = to_regclass($1) and datid = (select oid from pg_database where datname = current_database())
		order by pid`, "public."+index)
	if err != nil {
		t.Fatalf("read the builds of %s: %v", index, err)
	}
	pids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("read the builds of %s: %v", index, err)
	}
	return pids
}

func waitForBuild(t *testing.T, database *store.Store, index string) int32 {
	t.Helper()
	return testwait.Until(t, "a build of public."+index+" in progress", func() (int32, bool) {
		builds := buildsOf(t, database, index)
		if len(builds) == 0 {
			return 0, false
		}
		return builds[0], true
	})
}

func requireBuilds(t *testing.T, database *store.Store, index string, pid int32, when string) {
	t.Helper()
	if builds := buildsOf(t, database, index); len(builds) != 1 || builds[0] != pid {
		t.Errorf("%s, pg_stat_progress_create_index lists the builds %v of %s; want pid %d's alone", when, builds, index, pid)
	}
}

func buildPhase(t *testing.T, database *store.Store, pid int32) string {
	t.Helper()
	return migrateRead[string](t, database, `select coalesce((select phase from pg_stat_progress_create_index where pid = $1), '')`, pid)
}

func requireBuiltByTheJob(t *testing.T, database *store.Store, pid int32) {
	t.Helper()
	if application := migrateRead[string](t, database, `select coalesce((select application_name from pg_stat_activity where pid = $1), '')`, pid); application != store.IndexBuildApplication {
		t.Errorf("the build's backend %d carries application_name %q; want the job's %q", pid, application, store.IndexBuildApplication)
	}
}

func requireNotValid(t *testing.T, database *store.Store, name, when string) {
	t.Helper()
	if _, valid, _ := indexState(t, database, name); valid {
		t.Errorf("%s, %s is valid; want it owed and not valid", when, name)
	}
}

func awaitValidIndexWithin(t *testing.T, database *store.Store, name string, since time.Time, within time.Duration) uint32 {
	t.Helper()
	oid := awaitValidIndex(t, database, name)
	if took := time.Since(since); took > within {
		t.Errorf("%s turned valid %s after the transaction ended; want within %s", name, took.Round(time.Millisecond), within)
	}
	return oid
}

const alertFiltersVariable = "DISPATCH_TEST_ALERT_FILTERS"

type alertFilters struct {
	Commit           string `json:"commit"`
	Failed           string `json:"failed"`
	Overdue          string `json:"overdue"`
	OverdueAutoClose string `json:"overdue_auto_close"`
}

func checkAlertFilters(t *testing.T, line, selects string) {
	t.Helper()
	t.Run("alert filters", func(t *testing.T) {
		raw := os.Getenv(alertFiltersVariable)
		if raw == "" {
			t.Skipf("%s is unset, so no filter of the deployment's is read", alertFiltersVariable)
		}
		var filters alertFilters
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&filters); err != nil {
			t.Fatalf("read %s: %v", alertFiltersVariable, err)
		}
		if filters.Commit == "" || filters.Failed == "" || filters.Overdue == "" || filters.OverdueAutoClose == "" {
			t.Fatalf("%s names no commit, failed filter, overdue filter or overdue auto-close: %+v", alertFiltersVariable, filters)
		}
		t.Logf("the filters of theorem-labs/agent-infra at %s", filters.Commit)
		autoClose, err := time.ParseDuration(filters.OverdueAutoClose)
		if err != nil {
			t.Fatalf("read the overdue policy's auto-close %q: %v", filters.OverdueAutoClose, err)
		}
		if autoClose <= platform.IndexBuildOverdueEvery {
			t.Errorf("the overdue policy closes %s after a line; want longer than the overdue check's read interval, %s", autoClose, platform.IndexBuildOverdueEvery)
		}
		for _, policy := range []struct{ name, filter string }{{"failed", filters.Failed}, {"overdue", filters.Overdue}} {
			text, structured, err := alertFilterSelects(policy.filter, line)
			if err != nil {
				t.Fatalf("the %s filter: %v", policy.name, err)
			}
			if want := policy.name == selects; text != want || structured != want {
				t.Errorf("the %s filter selects the line's text entry %t and its structured entry %t; want %t and %t\nfilter: %s\nline: %s",
					policy.name, text, structured, want, want, policy.filter, line)
			}
		}
	})
}
