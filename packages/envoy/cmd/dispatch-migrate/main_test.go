package main

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestVersionsAppliesExactlyTheListedVersions(t *testing.T) {
	dsn := storetest.Empty(t)
	database := openTestStore(t, dsn)
	migrations, err := pgmigrate.LoadBuilt(os.DirFS("../../internal/dispatch/store"), "migrations")
	if err != nil {
		t.Fatalf("read expected migration versions: %v", err)
	}
	// Version 25 only creates the asks_session_author_created_at_id_idx index.
	// No later migration uses the index.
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

	checkRun := func(args []string, wantRecorded, wantPrinted []int) {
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

	checkRun([]string{"--database-url", dsn, "--versions-file", writeVersionsFile(t, "\n \t\n")}, nil, nil)

	// The file is out of order and includes a blank line and a repeated version.
	var file strings.Builder
	fmt.Fprintf(&file, "%d\n\n", highest)
	for _, version := range listed {
		fmt.Fprintln(&file, version)
	}
	args := []string{"--database-url", dsn, "--versions-file", writeVersionsFile(t, file.String())}
	checkRun(args, listed, listed)
	checkRun(args, listed, nil)
	checkRun([]string{"--database-url", dsn}, all, remaining)
	checkRun([]string{"--database-url", dsn}, all, nil)
}

func TestVersionsRefusesAVersionNoMigrationCarries(t *testing.T) {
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

func TestVersionsRefusesMalformedLineWithoutPrintingIt(t *testing.T) {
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
