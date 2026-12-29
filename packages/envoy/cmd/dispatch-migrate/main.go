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
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/pgdsn/pgdsnflag"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("dispatch-migrate", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	databaseURL := flags.String("database-url", "", "the Postgres URL of the database to migrate (required unless --database-url-env is set)")
	databaseURLEnv := flags.String("database-url-env", "", "the name of the environment variable that holds the Postgres DSN (required unless --database-url is set)")
	migrationsDir := flags.String("migrations-dir", "", "read migration files from this directory and apply this build's earlier-text list. Use a directory from main's history at or after the listed texts (default: use the embedded migrations)")
	versionsFile := flags.String("versions-file", "", "read the migration versions to apply from this file (default: apply all migrations)")
	if err := flags.Parse(args); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stderr, "dispatch-migrate: %s; the argument is not printed, since it can be a database URL and its password\n", pgdsnflag.FlagRefusal(flags.Name(), err))
		}
		flags.SetOutput(stderr)
		flags.PrintDefaults()
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "dispatch-migrate: %d unexpected argument(s), not printed, since one can be a database URL and its password; the command takes flags alone: give the database as --database-url or --database-url-env\n", flags.NArg())
		return 2
	}
	var useDatabaseURL, useDatabaseURLEnv, useVersionsFile bool
	var migrationFS fs.FS
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "database-url":
			useDatabaseURL = true
		case "database-url-env":
			useDatabaseURLEnv = true
		case "migrations-dir":
			migrationFS = os.DirFS(*migrationsDir)
		case "versions-file":
			useVersionsFile = true
		}
	})
	if useDatabaseURL && useDatabaseURLEnv {
		fmt.Fprintln(stderr, "dispatch-migrate: --database-url and --database-url-env cannot be used together")
		return 2
	}
	if !useDatabaseURL && !useDatabaseURLEnv {
		fmt.Fprintln(stderr, "dispatch-migrate: --database-url or --database-url-env is required")
		return 2
	}
	databaseFlag := "--database-url"
	if useDatabaseURLEnv {
		if *databaseURLEnv == "" || strings.ContainsAny(*databaseURLEnv, "=\x00") {
			fmt.Fprintln(stderr, "dispatch-migrate: --database-url-env requires a valid environment variable name")
			return 2
		}
		value, ok := os.LookupEnv(*databaseURLEnv)
		if !ok || strings.TrimSpace(value) == "" {
			fmt.Fprintln(stderr, "dispatch-migrate: --database-url-env requires a set environment variable with a nonempty, non-whitespace value")
			return 2
		}
		// pgx takes what a DSN leaves out from PGHOST, PGAPPNAME and its other variables, and an error
		// prints the host: a DSN left in one of them would be printed with its password.
		if err := os.Unsetenv(*databaseURLEnv); err != nil {
			fmt.Fprintf(stderr, "dispatch-migrate: clear the variable that --database-url-env names: %v\n", err)
			return 2
		}
		*databaseURL = value
		databaseFlag = "--database-url-env"
	}
	if err := pgdsnflag.CheckFlag(databaseFlag, *databaseURL); err != nil {
		fmt.Fprintf(stderr, "dispatch-migrate: %v\n", err)
		return 2
	}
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

func readVersions(path string) ([]int, error) {
	file, err := os.Open(path)
	if err != nil {
		if pathErr, ok := err.(*os.PathError); ok {
			err = pathErr.Err
		}
		return nil, fmt.Errorf("open --versions-file: %w", err)
	}
	defer file.Close()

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

	applied, err := database.MigrateVersions(ctx, migrationFS, versions)
	slices.Sort(applied)
	return errors.Join(err, printVersions(applied, out))
}

func printVersions(versions []int, out io.Writer) error {
	for _, version := range versions {
		if _, err := fmt.Fprintln(out, version); err != nil {
			return fmt.Errorf("print migration version: %w", err)
		}
	}
	return nil
}
