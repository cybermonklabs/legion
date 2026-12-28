package main

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	pgmigrate.DefaultDeadlineForTest(testwait.MainGiveUpAt())
	os.Exit(storetest.RunProcesses(0, 0, func(int) int { return testwait.Run(m) }, false))
}

func TestVersionsAppliesExactlyTheListedVersions(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	database := openTestStore(t, dsn)
	migrations, err := pgmigrate.LoadBuilt(os.DirFS("../../internal/dispatch/store"), "migrations")
	if err != nil {
		t.Fatalf("read expected migration versions: %v", err)
	}
	const omitted, highest = 25, 26
	var listed, remaining, all []int
	for _, migration := range migrations {
		version := migration.Version
		all = append(all, version)
		if version <= highest && version != omitted {
			listed = append(listed, version)
		} else {
			remaining = append(remaining, version)
		}
	}
	if !slices.Contains(remaining, omitted) || !slices.Contains(listed, highest) {
		t.Fatal("need migrations 25 and 26 to test a gap below the highest listed version")
	}

	checkMigrationRun(t, database, []string{"--database-url", dsn, "--versions-file", writeVersionsFile(t, "\n \t\n")}, nil, nil)

	var file strings.Builder
	fmt.Fprintf(&file, "%d\n\n", highest)
	for _, version := range listed {
		fmt.Fprintln(&file, version)
	}
	args := []string{"--database-url", dsn, "--versions-file", writeVersionsFile(t, file.String())}
	checkMigrationRun(t, database, args, listed, listed)
	checkMigrationRun(t, database, args, listed, nil)
	checkMigrationRun(t, database, []string{"--database-url", dsn}, all, remaining)
	checkMigrationRun(t, database, []string{"--database-url", dsn}, all, nil)
}

// If this test fails because it is brittle, delete it.
func TestVersionsRefusesAVersionNoMigrationCarries(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	database := openTestStore(t, dsn)
	path := writeVersionsFile(t, fmt.Sprintf("1\n%d\n0\n", math.MaxInt))
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--database-url", dsn, "--versions-file", path}, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 {
		t.Errorf("run = %d, stdout = %q; want 1 with empty stdout", code, stdout.String())
	}
	want := fmt.Sprintf("dispatch-migrate: no embedded migration carries these versions: [0 %d] (none applied)\n", math.MaxInt)
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	requireNoVersionTable(t, database)
}

// If this test fails because it is brittle, delete it.
func TestVersionsRefusesMalformedLineWithoutPrintingIt(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	database := openTestStore(t, dsn)
	path := writeVersionsFile(t, "1\n\n2 not-an-integer\n")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--database-url", dsn, "--versions-file", path}, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 {
		t.Errorf("run = %d, stdout = %q; want 1 with empty stdout", code, stdout.String())
	}
	if want := "dispatch-migrate: --versions-file line 3: expected one integer\n"; stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	requireNoVersionTable(t, database)
}

func TestMigrationsDirAppliesTheDirectorysVersions(t *testing.T) {
	t.Parallel()
	const source = "../../internal/dispatch/store/migrations"
	migrations, err := pgmigrate.LoadBuilt(os.DirFS(source), ".")
	if err != nil {
		t.Fatalf("read expected migration versions: %v", err)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(source)); err != nil {
		t.Fatalf("copy migration files: %v", err)
	}
	keep := len(migrations) - 3
	for _, migration := range migrations[keep:] {
		stem := strings.TrimSuffix(migration.Name, ".up.sql")
		for _, suffix := range []string{".up.sql", ".down.sql", ".census.sql"} {
			if err := os.Remove(filepath.Join(dir, stem+suffix)); err != nil && !os.IsNotExist(err) {
				t.Fatalf("remove %s%s: %v", stem, suffix, err)
			}
		}
	}

	dsn := storetest.Empty(t)
	database := openTestStore(t, dsn)
	args := []string{"--database-url", dsn, "--migrations-dir", dir}

	absent := migrations[keep].Version
	file := writeVersionsFile(t, fmt.Sprintf("%d\n%d\n", migrations[0].Version, absent))
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append(args, "--versions-file", file), &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), fmt.Sprintf("versions: [%d]", absent)) {
		t.Fatalf("run = %d, stdout = %q, stderr = %q; want refusal naming version %d", code, stdout.String(), stderr.String(), absent)
	}
	requireNoVersionTable(t, database)

	var fileContents strings.Builder
	var all, listed, remaining []int
	for _, migration := range migrations[:keep] {
		version := migration.Version
		all = append(all, version)
		if version <= 26 && version != 25 {
			listed = append(listed, version)
			fmt.Fprintln(&fileContents, version)
		} else {
			remaining = append(remaining, version)
		}
	}
	checkMigrationRun(t, database, append(args, "--versions-file", writeVersionsFile(t, fileContents.String())), listed, listed)
	checkMigrationRun(t, database, args, all, remaining)
}

func TestMigrationsDirRefusesInvalidSetBeforeApplying(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	database := openTestStore(t, dsn)
	dir := t.TempDir()
	for name, contents := range map[string]string{
		"0001_valid.up.sql": "create table migration_probe (id integer);",
		"unexpected.txt":    "",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--database-url", dsn, "--migrations-dir", dir}, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "unexpected.txt") {
		t.Fatalf("run = %d, stdout = %q, stderr = %q; want refusal naming unexpected.txt", code, stdout.String(), stderr.String())
	}
	requireNoVersionTable(t, database)
}

// Processes that migrate one empty database at once each print only the versions they applied:
// between them they print every version once, however the migration lock orders them, and each
// version is printed by the process that applied it.
func TestConcurrentRunsPrintEachAppliedVersionOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	versions := []string{"1", "2", "3"}
	for _, version := range versions {
		name := "000" + version + "_concurrent.up.sql"
		statement := "create table concurrent_" + version + " as select current_setting('application_name') as runner;"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(statement), 0600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	const rounds, processes = 6, 4
	for round := range rounds {
		dsn := storetest.Empty(t)
		start := make(chan struct{})
		var wg sync.WaitGroup
		var stdout, stderr [processes]bytes.Buffer
		var codes [processes]int
		for i := range processes {
			named := dsn + "&application_name=" + runnerName(i)
			if !strings.Contains(dsn, "?") {
				named = dsn + "?application_name=" + runnerName(i)
			}
			wg.Go(func() {
				<-start
				codes[i] = run(t.Context(), []string{"--database-url", named, "--migrations-dir", dir}, &stdout[i], &stderr[i])
			})
		}
		close(start)
		wg.Wait()
		var printed []string
		for i := range processes {
			if codes[i] != 0 || stderr[i].Len() != 0 {
				t.Errorf("round %d, process %d: run = %d, stderr %q; want 0 with empty stderr", round, i, codes[i], stderr[i].String())
			}
			printed = append(printed, strings.Fields(stdout[i].String())...)
		}
		slices.Sort(printed)
		if !slices.Equal(printed, versions) {
			t.Errorf("round %d: the processes printed %v in all, want each of %v once", round, printed, versions)
		}
		database := openTestStore(t, dsn)
		for _, version := range versions {
			var runner string
			if err := database.Pool.QueryRow(t.Context(), "select runner from concurrent_"+version).Scan(&runner); err != nil {
				t.Fatalf("round %d: read which process applied version %s: %v", round, version, err)
			}
			for i := range processes {
				if got := slices.Contains(strings.Fields(stdout[i].String()), version); got != (runner == runnerName(i)) {
					t.Errorf("round %d: %s applied version %s, and process %d (%s) printed it: %t", round, runner, version, i, runnerName(i), got)
				}
			}
		}
	}
}

func runnerName(i int) string { return fmt.Sprintf("dispatch-migrate-runner-%d", i) }

// A run that records a migration and then fails on the next prints the version it recorded, and
// exits 1 naming the one that failed.
func TestARunThatFailsPartWayPrintsTheVersionsItRecorded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, statement := range map[string]string{
		"0001_first.up.sql":  "create table partial_first (id integer);",
		"0002_second.up.sql": "select 1 / 0;",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(statement), 0600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	dsn := storetest.Empty(t)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--database-url", dsn, "--migrations-dir", dir}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "0002_second") {
		t.Errorf("run = %d with stderr %q, want 1 naming 0002_second", code, stderr.String())
	}
	if stdout.String() != "1\n" {
		t.Errorf("stdout = %q, want the version the run recorded before it failed, %q", stdout.String(), "1\n")
	}
	database := openTestStore(t, dsn)
	rows, err := database.Pool.Query(t.Context(), "select version from schema_migrations order by version")
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil || !slices.Equal(recorded, []int{1}) {
		t.Errorf("schema_migrations records %v (%v), want [1]", recorded, err)
	}
}

func checkMigrationRun(t *testing.T, database *store.Store, args []string, wantRecorded, wantPrinted []int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), args, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("run = %d, want 0 with empty stderr; stderr %q", code, stderr.String())
	}
	rows, err := database.Pool.Query(t.Context(), "select version from schema_migrations order by version")
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("collect recorded versions: %v", err)
	}
	if !slices.Equal(recorded, wantRecorded) {
		t.Errorf("recorded %v, want %v", recorded, wantRecorded)
	}
	var want strings.Builder
	for _, version := range wantPrinted {
		fmt.Fprintln(&want, version)
	}
	if stdout.String() != want.String() {
		t.Errorf("stdout = %q, want %q", stdout.String(), want.String())
	}
}

func writeVersionsFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "versions")
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatalf("write versions file: %v", err)
	}
	return path
}

func requireNoVersionTable(t *testing.T, database *store.Store) {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(t.Context(), "select to_regclass('schema_migrations') is not null").Scan(&exists); err != nil {
		t.Fatalf("look for schema_migrations: %v", err)
	}
	if exists {
		t.Error("the refused run created schema_migrations")
	}
}

func openTestStore(t *testing.T, dsn string) *store.Store {
	t.Helper()
	database, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatalf("open the test database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	return database
}

func TestRunRefusesDatabaseURLsWithoutPrintingTheirValues(t *testing.T) {
	t.Parallel()
	at := "@"
	dsn := "postgres://dispatch:madeuphead" + at + "db.example.invalid/dispatch"
	spilling := "postgres://dispatch:madeuphead" + at + "madeuptail" + at + "db.example.invalid/dispatch"
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"unescaped at sign", []string{"--database-url", spilling}, `--database-url cannot be read: it holds an "@" after its user name and password`},
		{"unreadable pool size", []string{"--database-url", dsn + "?pool_max_conns=abc"}, "connect to Postgres: --database-url cannot be parsed as a Postgres DSN"},
		{"missing versions file argument", []string{"--versions-file"}, `"-versions-file" needs a value, and none follows it`},
		{"unknown flag with a value", []string{"--unknown=" + dsn}, `"-unknown" is no flag dispatch-migrate takes`},
		{"three dashes", []string{"---database-url=" + dsn}, `"---database-url" has no flag's syntax`},
		{"URL as flag name", []string{"-" + dsn}, `an argument beginning with "-" is no flag dispatch-migrate takes`},
		{"URL as positional argument", []string{dsn}, "1 unexpected argument(s), not printed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), tc.args, &stdout, &stderr); code != 2 || stdout.Len() != 0 {
				t.Errorf("run = %d, stdout = %q; want 2 with empty stdout", code, stdout.String())
			}
			if want := "dispatch-migrate: " + tc.want; !strings.HasPrefix(stderr.String(), want) {
				t.Errorf("stderr = %q, want prefix %q", stderr.String(), want)
			}
			for _, part := range []string{"madeuphead", "madeuptail", "db.example.invalid"} {
				if strings.Contains(stderr.String(), part) {
					t.Errorf("stderr quotes part of the database URL: %q", stderr.String())
				}
			}
		})
	}
}
