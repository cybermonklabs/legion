package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/eval"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	err := seed(ctx, os.Args[1:])
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "going-eval:", err)
		os.Exit(1)
	}
}

func seed(ctx context.Context, args []string) error {
	const usage = "usage: going-eval seed --database-url <local PostgreSQL URL> [--envoy-fixture-out <path>]"
	if len(args) == 0 || args[0] != "seed" {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet("seed", flag.ContinueOnError)
	databaseURL := flags.String("database-url", "", "local synthetic seed database")
	fixturePath := flags.String("envoy-fixture-out", "", "write the synthetic Envoy session roster")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *databaseURL == "" || flags.NArg() != 0 {
		return errors.New(usage)
	}
	config, err := pgx.ParseConfig(*databaseURL)
	if err != nil {
		return errors.New("invalid seed database URL")
	}
	if !localHost(config.Host) {
		return errors.New("seed database must be on a Unix socket or loopback")
	}
	for _, fallback := range config.Fallbacks {
		if !localHost(fallback.Host) {
			return errors.New("seed database fallback must be on a Unix socket or loopback")
		}
	}
	fixture, err := eval.LoadSeed(eval.Files)
	if err != nil {
		return err
	}
	database, err := store.Open(ctx, *databaseURL)
	if err != nil {
		return errors.New("open local seed database")
	}
	defer database.Pool.Close()
	if err := eval.RefuseOtherProjects(ctx, database, fixture); err != nil {
		return err
	}
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate local seed database: %w", err)
	}
	if _, err := eval.WriteSeed(ctx, database, fixture); err != nil {
		return err
	}
	if *fixturePath != "" {
		sessions, err := json.Marshal(fixture.Sessions)
		if err != nil {
			return err
		}
		if err := os.WriteFile(*fixturePath, append(sessions, '\n'), 0600); err != nil {
			return fmt.Errorf("write Envoy session roster: %w", err)
		}
	}
	fmt.Printf("Synthetic eval seed ready (%d issues, %d sessions)\n", len(fixture.Issues), len(fixture.Sessions))
	return nil
}

func localHost(host string) bool {
	return filepath.IsAbs(host) || host == "localhost" || net.ParseIP(host).IsLoopback()
}
