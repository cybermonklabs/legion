package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const rowSecurityUsage = "row-security: turn the row policies on for requests with `envoy-dispatch row-security on`, " +
	"off with `envoy-dispatch row-security off`, and read how they stand with `envoy-dispatch row-security status`"

func rowSecurity(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	if len(args) != 1 || !slices.Contains([]string{"on", "off", "status"}, args[0]) {
		fmt.Fprintln(stderr, rowSecurityUsage)
		return 2
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "row-security", databaseURL, stderr)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	ctx = poolguard.WithTransactionTracking(ctx)
	var err error
	var refused bool
	switch args[0] {
	case "on":
		refused, err = turnRowSecurityOn(ctx, database, stdout, stderr)
	case "off":
		refused, err = turnRowSecurityOff(ctx, database, stdout, stderr)
	case "status":
		err = rowSecurityStatus(ctx, database, stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "row-security: %v\n", err)
	}
	if err != nil || refused {
		return 1
	}
	return 0
}

func turnRowSecurityOn(ctx context.Context, database *store.Store, stdout, stderr io.Writer) (refused bool, err error) {
	since, missing, err := database.TurnRowSecurityOn(ctx)
	if err != nil {
		return false, err
	}
	if len(missing) > 0 {
		printReasons(stderr, "row-security: row security stays off, because", missing)
		return true, nil
	}
	fmt.Fprintf(stdout, "row-security: row security is on since %s\n", since.UTC().Format(time.RFC3339))
	return false, nil
}

func turnRowSecurityOff(ctx context.Context, database *store.Store, stdout, stderr io.Writer) (refused bool, err error) {
	hidden, err := database.TurnRowSecurityOff(ctx)
	if err != nil {
		return false, err
	}
	if len(hidden) > 0 {
		printReasons(stderr, "row-security: row security stays as it is, because", hidden)
		return true, nil
	}
	fmt.Fprintln(stdout, "row-security: row security is off")
	return false, nil
}

func rowSecurityStatus(ctx context.Context, database *store.Store, stdout io.Writer) error {
	since, gaps, err := database.RowSecurityGaps(ctx)
	if err != nil {
		return err
	}
	if since == nil {
		fmt.Fprintln(stdout, "row-security: row security is off")
	} else {
		fmt.Fprintf(stdout, "row-security: row security is on since %s\n", since.UTC().Format(time.RFC3339))
	}
	if len(gaps) == 0 {
		fmt.Fprintln(stdout, "row-security: a project can become private, and a person limited")
		return nil
	}
	printReasons(stdout, "row-security: no project can become private and no person limited yet, because", gaps)
	return nil
}

func printReasons(out io.Writer, head string, reasons []string) {
	fmt.Fprintln(out, head)
	for _, reason := range reasons {
		fmt.Fprintf(out, "  - %s\n", reason)
	}
}
