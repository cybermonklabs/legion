package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	requiredDisposableDBName = docs.OwedClassifierDisposableDatabase
	requiredInitialMigration = 114
	migrateTimeout           = 150 * time.Second
)

type migrateFrame struct {
	Record          string           `json:"record"`
	Status          string           `json:"status"`
	Database        string           `json:"database"`
	MigrationBefore int              `json:"migration_before"`
	MigrationAfter  int              `json:"migration_after"`
	StderrDetail    string           `json:"stderr_detail"`
	FailureMetadata *failureMetadata `json:"failure_metadata,omitempty"`
}

func emit(w io.Writer, frame migrateFrame) int {
	b, _ := json.Marshal(frame)
	_, _ = fmt.Fprintf(w, "%s\n", b)
	if frame.Status == "ok" {
		return 0
	}
	return 1
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

func run(ctx context.Context, args []string, envDSN string, stdout, stderr io.Writer) int {
	slog.SetDefault(slog.New(slog.DiscardHandler))

	fs := flag.NewFlagSet("dispatch-migrate-copy", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pgFile := fs.String("pg-file", "", "")
	allowDB := fs.String("database-name", requiredDisposableDBName, "")
	if err := fs.Parse(args); err != nil {
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "invalid_arguments", Database: "withheld", StderrDetail: "withheld-by-policy"})
	}
	if fs.NArg() > 0 || *allowDB != requiredDisposableDBName {
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "disallowed_database_name", Database: "withheld", StderrDetail: "withheld-by-policy"})
	}

	dsn := strings.TrimSpace(envDSN)
	if *pgFile != "" {
		raw, err := os.ReadFile(*pgFile)
		if err != nil {
			return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "pg_file_read_failed", Database: requiredDisposableDBName, StderrDetail: "withheld-by-policy"})
		}
		dsn = strings.TrimSpace(string(raw))
	}
	if dsn == "" {
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "missing_database_url", Database: requiredDisposableDBName, StderrDetail: "withheld-by-policy"})
	}

	runCtx, cancel := context.WithTimeout(ctx, migrateTimeout)
	defer cancel()

	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "invalid_database_url", Database: requiredDisposableDBName, StderrDetail: "withheld-by-policy"})
	}
	if !isLoopbackHost(cfg.Host) {
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "disallowed_database_host", Database: "withheld", StderrDetail: "withheld-by-policy"})
	}
	cfg.ConnectTimeout = 10 * time.Second
	conn, err := pgx.ConnectConfig(runCtx, cfg)
	if err != nil {
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "db_connect_failed", Database: requiredDisposableDBName, StderrDetail: "withheld-by-policy"})
	}
	var currentDB string
	var beforeMig int
	err = conn.QueryRow(runCtx, `select current_database(), coalesce((select max(version) from public.schema_migrations), 0)`).Scan(&currentDB, &beforeMig)
	_ = conn.Close(context.Background())
	if err != nil {
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "preflight_read_failed", Database: requiredDisposableDBName, StderrDetail: "withheld-by-policy"})
	}
	if currentDB != requiredDisposableDBName {
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "disallowed_database_name", Database: "withheld", MigrationBefore: beforeMig, StderrDetail: "withheld-by-policy"})
	}
	if beforeMig != requiredInitialMigration {
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "unexpected_initial_migration", Database: requiredDisposableDBName, MigrationBefore: beforeMig, StderrDetail: "withheld-by-policy"})
	}

	// The harness's own server opens with store.Open (no test pool budget), so the copy does too.
	database, err := store.Open(runCtx, dsn)
	if err != nil {
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "store_open_failed", Database: requiredDisposableDBName, MigrationBefore: beforeMig, StderrDetail: "withheld-by-policy"})
	}
	defer database.Pool.Close()

	migrateStarted := time.Now()
	if err := database.Migrate(runCtx); err != nil {
		metadata := classifyMigrateFailure(err, runCtx.Err(), time.Since(migrateStarted))
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "migrate_failed", Database: requiredDisposableDBName, MigrationBefore: beforeMig, StderrDetail: "withheld-by-policy", FailureMetadata: &metadata})
	}

	var afterMig int
	if err := database.Pool.QueryRow(runCtx, `select coalesce(max(version), 0) from public.schema_migrations`).Scan(&afterMig); err != nil {
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "postflight_read_failed", Database: requiredDisposableDBName, MigrationBefore: beforeMig, StderrDetail: "withheld-by-policy"})
	}
	if afterMig != docs.OwedClassifierExpectedMigration {
		return emit(stderr, migrateFrame{Record: "disposable-copy-migrated", Status: "unexpected_final_migration", Database: requiredDisposableDBName, MigrationBefore: beforeMig, MigrationAfter: afterMig, StderrDetail: "withheld-by-policy"})
	}

	return emit(stdout, migrateFrame{
		Record:          "disposable-copy-migrated",
		Status:          "ok",
		Database:        requiredDisposableDBName,
		MigrationBefore: beforeMig,
		MigrationAfter:  afterMig,
		StderrDetail:    "withheld-by-policy",
	})
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Getenv("DATABASE_URL"), os.Stdout, os.Stderr))
}
