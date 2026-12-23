package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func placementCommand(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	const usage = "placement: use `envoy-dispatch placement activate --compatible-commit <commit> [--compatible-commit <commit> ...] --lock-timeout <duration> --transaction-timeout <duration>`"
	if len(args) == 0 || args[0] != "activate" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	var bounds store.PlacementBounds
	var commits []string
	flags := flag.NewFlagSet("placement activate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, usage) }
	flags.DurationVar(&bounds.Lock, "lock-timeout", 0, "maximum wait for each PostgreSQL lock")
	flags.DurationVar(&bounds.Transaction, "transaction-timeout", 0, "maximum duration of the PostgreSQL transaction")
	flags.Func("compatible-commit", "exact build commit from verified release provenance (repeatable)", func(value string) error {
		commits = append(commits, value)
		return nil
	})
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 || bounds.Lock <= 0 || bounds.Transaction <= 0 || len(commits) == 0 {
		flags.Usage()
		return 2
	}
	databaseURL := env.get("DATABASE_URL")
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(stderr, "placement: DATABASE_URL is required")
		return 1
	}
	db, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(stderr, "placement: open database: %v\n", err)
		return 1
	}
	defer db.Pool.Close()
	already, err := db.ActivatePlacement(ctx, bounds, commits)
	if err != nil {
		fmt.Fprintf(stderr, "placement activate: %v\n", err)
		return 1
	}
	if already {
		fmt.Fprintln(stdout, "placement already active; record and four trigger definitions verified")
	} else {
		fmt.Fprintln(stdout, "placement activated")
	}
	return 0
}
