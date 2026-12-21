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

// databaseConfig reads the one setting the database commands take, BROKER_DATABASE_URL
// (config.LoadDatabase), refuses a URL pgdsn refuses, and parses it before any connection, so a
// malformed connection or pool option is a configuration error, not a connection failure. A
// parse failure is pgdsn.ConnectError's, which names the setting without its value.
func databaseConfig() (config.Config, error) {
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		return config.Config{}, err
	}
	if err := pgdsn.Refusal(store.DSNSetting, cfg.DatabaseURL); err != nil {
		return config.Config{}, err
	}
	if _, err := pgxpool.ParseConfig(cfg.DatabaseURL); err != nil {
		return config.Config{}, pgdsn.ConnectError(store.DSNSetting, cfg.DatabaseURL, err)
	}
	return cfg, nil
}

// openPreparedMigrations opens cfg's database for a migration-class command with databaseOptions'
// sign-in hooks: store.OpenPreparedMigrations checks the LOGIN's prepared migration authority
// read-only, then selects the migration role at connection startup. It exposes no serving Store.
func openPreparedMigrations(ctx context.Context, cfg config.Config) (*store.PreparedMigrations, error) {
	opts, err := databaseOptions(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return store.OpenPreparedMigrations(ctx, cfg.DatabaseURL, opts...)
}

// migrate reads only database configuration and uses the server's sign-in hooks.
// It binds no listener and has no serving-startup deadline. SIGINT or SIGTERM
// cancels database work, leaving a failed concurrent build unrecorded for retry.
func migrate(ctx context.Context, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Configuration, refusal and parse failures are usage/configuration (2), not a database
	// connection or migration failure (1).
	cfg, err := databaseConfig()
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", migrateCommand, err)
		return 2
	}
	st, err := openPreparedMigrations(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", migrateCommand, err)
		return 1
	}
	defer st.Close()
	if err := st.MigrateAll(ctx); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", migrateCommand, err)
		return 1
	}
	fmt.Fprintf(stdout, "%s: all migrations applied\n", migrateCommand)
	return 0
}
