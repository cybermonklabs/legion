package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/pgdsn"
)

const migrateCommand = "migrate"

// migrate reads only database configuration and uses the server's sign-in hooks.
// It binds no listener and has no serving-startup deadline. SIGINT or SIGTERM
// cancels database work, leaving a failed concurrent build unrecorded for retry.
func migrate(ctx context.Context, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", migrateCommand, err)
		return 2
	}
	if err := pgdsn.Refusal(store.DSNSetting, cfg.DatabaseURL); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", migrateCommand, err)
		return 2
	}
	// Parse before connecting so malformed connection or pool options are usage/
	// configuration (2), not a database connection or migration failure (1).
	if _, err := pgxpool.ParseConfig(cfg.DatabaseURL); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", migrateCommand, pgdsn.ConnectError(store.DSNSetting, cfg.DatabaseURL, err))
		return 2
	}
	opts, err := databaseOptions(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", migrateCommand, err)
		return 1
	}
	st, err := store.OpenPreparedMigrations(ctx, cfg.DatabaseURL, opts...)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", migrateCommand, err)
		return 1
	}
	defer st.Close()
	if err := st.MigrateAll(ctx); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", migrateCommand, err)
		return 1
	}
	fmt.Fprintln(stdout, "migrate: all migrations applied")
	return 0
}
