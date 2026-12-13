package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

)

func TestMigrateCopyRefusesDisallowedDatabaseHostAndUnexpectedMigration(t *testing.T) {
	secret := strings.Join([]string{"SYNTH", "MIGRATE", "SECRET", "777"}, "_")

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"--database-name=dispatch"}, (&url.URL{Scheme: "postgres", User: url.UserPassword("u", secret), Host: "127.0.0.1:1", Path: "/dispatch"}).String(), &stdout, &stderr)
	if code == 0 || stdout.Len() != 0 {
		t.Fatalf("disallowed db name must fail with empty stdout, got code=%d", code)
	}
	if strings.Contains(stderr.String(), secret) {
		t.Fatalf("secret leaked in stderr")
	}
	var frame migrateFrame
	if err := json.Unmarshal(stderr.Bytes(), &frame); err != nil || frame.Status != "disallowed_database_name" || frame.Database != "withheld" || frame.StderrDetail != "withheld-by-policy" {
		t.Fatalf("unexpected migrate refusal frame: %q", stderr.String())
	}

	// Non-loopback host must be refused before connecting.
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), nil, (&url.URL{Scheme: "postgres", User: url.UserPassword("u", secret), Host: "10.0.0.5:5432", Path: "/" + requiredDisposableDBName}).String(), &stdout, &stderr)
	if code == 0 || stdout.Len() != 0 || strings.Contains(stderr.String(), secret) || strings.Contains(stderr.String(), "10.0.0.5") {
		t.Fatalf("remote host must fail cleanly: code=%d stderr=%q", code, stderr.String())
	}
	if err := json.Unmarshal(stderr.Bytes(), &frame); err != nil || frame.Status != "disallowed_database_host" {
		t.Fatalf("unexpected remote host frame: %q", stderr.String())
	}

	// An empty local database must be refused because its migration is not 114.
	baseDSN := strings.TrimSpace(os.Getenv("LEGION_TEST_PG_DSN"))
	if baseDSN == "" {
		t.Skip("LEGION_TEST_PG_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	adminConn, err := pgx.Connect(ctx, baseDSN)
	if err != nil {
		t.Fatalf("connect admin testpg: %v", err)
	}
	t.Cleanup(func() { _ = adminConn.Close(context.Background()) })

	// Create our own fixture without deleting a database left by another caller.
	if _, err := adminConn.Exec(ctx, "create database "+requiredDisposableDBName); err != nil {
		t.Fatalf("create synthetic disposable db: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		if _, err := adminConn.Exec(cleanCtx, "drop database "+requiredDisposableDBName+" with (force)"); err != nil {
			t.Errorf("drop owned synthetic database: %v", err)
		}
	})

	cfg, _ := pgx.ParseConfig(baseDSN)
	dispDSN := fmt.Sprintf("postgres://%s@%s:%d/%s?sslmode=disable", cfg.User, cfg.Host, cfg.Port, requiredDisposableDBName)

	// (a) Empty DB (migration 0 != 114) must be refused with unexpected_initial_migration.
	c0, err := pgx.Connect(ctx, dispDSN)
	if err != nil {
		t.Fatalf("connect empty disposable db: %v", err)
	}
	_, err = c0.Exec(ctx, `create table public.schema_migrations (version bigint primary key)`)
	_ = c0.Close(context.Background())
	if err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run(ctx, nil, dispDSN, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected refusal on migration 0 != 114")
	}
	if err := json.Unmarshal(stderr.Bytes(), &frame); err != nil || frame.Status != "unexpected_initial_migration" || frame.MigrationBefore != 0 {
		t.Fatalf("unexpected initial-migration refusal frame: %q", stderr.String())
	}
}
