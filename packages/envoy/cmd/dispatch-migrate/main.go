// Command dispatch-migrate applies Dispatch migrations without starting the server. It prints
// newly recorded versions in order, one per line. It reads the embedded migrations unless
// --migrations-dir names a directory containing migration files from another tree.
// It applies all migrations in that set unless --versions-file lists specific versions.
// The versions file takes one integer per line. Blank lines are ignored.
//
// Usage:
//
//	go run ./cmd/dispatch-migrate --database-url <url> [--migrations-dir <dir>] [--versions-file <path>]
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/pgdsn"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("dispatch-migrate", flag.ContinueOnError)
	// The flag package quotes refused values, which can hold database passwords.
	flags.SetOutput(io.Discard)
	databaseURL := flags.String("database-url", "", "the Postgres URL of the database to migrate (required)")
	migrationsDir := flags.String("migrations-dir", "", "read migration files from this directory (default: use the embedded migrations)")
	versionsFile := flags.String("versions-file", "", "read the migration versions to apply from this file (default: apply all migrations)")
	if err := flags.Parse(args); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stderr, "dispatch-migrate: %s; the argument is not printed, since it can be a database URL and its password\n", flagRefusal(err))
		}
		flags.SetOutput(stderr)
		flags.PrintDefaults()
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "dispatch-migrate: %d unexpected argument(s), not printed, since one can be a database URL and its password; the command takes flags alone: give the database as --database-url\n", flags.NArg())
		return 2
	}
	if err := checkDatabaseURL(*databaseURL); err != nil {
		fmt.Fprintf(stderr, "dispatch-migrate: %v\n", err)
		return 2
	}
	var useVersionsFile bool
	var migrationFS fs.FS
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "migrations-dir":
			migrationFS = os.DirFS(*migrationsDir)
		case "versions-file":
			useVersionsFile = true
		}
	})
	var versions []int
	if useVersionsFile {
		var err error
		versions, err = readVersions(*versionsFile)
		if err != nil {
			fmt.Fprintf(stderr, "dispatch-migrate: %v\n", err)
			return 1
		}
	}
	if err := migrate(ctx, *databaseURL, migrationFS, versions, stdout); err != nil {
		fmt.Fprintf(stderr, "dispatch-migrate: %v\n", err)
		return 1
	}
	return 0
}

func checkDatabaseURL(databaseURL string) error {
	if strings.TrimSpace(databaseURL) == "" {
		return errors.New("--database-url is required")
	}
	// Report the flag the operator set, not the store's DATABASE_URL setting.
	if err := pgdsn.Refusal("--database-url", databaseURL); err != nil {
		return err
	}
	if _, err := pgxpool.ParseConfig(databaseURL); err != nil {
		return pgdsn.ConnectError("--database-url", databaseURL, err)
	}
	return nil
}

var flagNameShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

// As in dispatch-seed, print only the name, and only if it has a flag name's shape. A URL
// preceded by a dash can itself be the name the flag package refused.
func flagRefusal(err error) string {
	text := err.Error()
	for prefix, why := range map[string]string{
		"flag needs an argument: ":        "needs a value, and none follows it",
		"flag provided but not defined: ": "is no flag dispatch-migrate takes",
		"bad flag syntax: ":               "has no flag's syntax",
	} {
		if word, ok := strings.CutPrefix(text, prefix); ok {
			name, _, _ := strings.Cut(strings.TrimLeft(word, "-"), "=")
			if flagNameShape.MatchString(name) {
				dashes := word[:len(word)-len(strings.TrimLeft(word, "-"))]
				return fmt.Sprintf("%q %s", dashes+name, why)
			}
			return "an argument beginning with \"-\" " + why
		}
	}
	return "an argument cannot be read as a flag"
}

func readVersions(path string) ([]int, error) {
	file, err := os.Open(path)
	if err != nil {
		// A flag value can be a database URL passed as the wrong argument.
		if pathErr, ok := err.(*os.PathError); ok {
			err = pathErr.Err
		}
		return nil, fmt.Errorf("open --versions-file: %w", err)
	}
	defer file.Close()

	// A non-nil empty list selects no migrations. Only an omitted flag selects all.
	versions := []int{}
	scanner := bufio.NewScanner(file)
	line := 0
	for scanner.Scan() {
		line++
		text := scanner.Text()
		if strings.TrimSpace(text) == "" {
			continue
		}
		version, err := strconv.Atoi(text)
		if err != nil {
			return nil, fmt.Errorf("--versions-file line %d: expected one integer", line)
		}
		versions = append(versions, version)
	}
	if err := scanner.Err(); err != nil {
		if pathErr, ok := err.(*os.PathError); ok {
			err = pathErr.Err
		}
		return nil, fmt.Errorf("read --versions-file at line %d: %w", line+1, err)
	}
	return versions, nil
}

func migrate(ctx context.Context, databaseURL string, migrationFS fs.FS, versions []int, out io.Writer) error {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Pool.Close()

	before, err := recordedVersions(ctx, database)
	if err != nil {
		return err
	}
	err = database.MigrateVersions(ctx, migrationFS, versions)
	// A failed migration does not roll back earlier versions. Report those too.
	return errors.Join(err, printNewVersions(ctx, database, before, out))
}

func recordedVersions(ctx context.Context, database *store.Store) ([]int, error) {
	rows, err := database.Pool.Query(ctx, "select version from schema_migrations order by version")
	var versions []int
	if err == nil {
		versions, err = pgx.CollectRows(rows, pgx.RowTo[int])
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42P01" { // undefined_table on an empty database
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	return versions, nil
}

func printNewVersions(ctx context.Context, database *store.Store, before []int, out io.Writer) error {
	after, err := recordedVersions(ctx, database)
	if err != nil {
		return err
	}
	for _, version := range after {
		for len(before) > 0 && before[0] < version {
			before = before[1:]
		}
		if len(before) > 0 && before[0] == version {
			continue
		}
		if _, err := fmt.Fprintln(out, version); err != nil {
			return fmt.Errorf("print migration version: %w", err)
		}
	}
	return nil
}
