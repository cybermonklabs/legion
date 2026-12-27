package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func census(ctx context.Context, args []string, databaseURL string, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("census", flag.ContinueOnError)
	flags.SetOutput(errOut)
	storeSide := flags.Bool("store", false,
		"census the graph's node and tuple store against the tables that project it")
	sizing := flags.Bool("sizing", false,
		"with --store, add the growth pass: the write rate, each table's size, and a year's projection")
	verbose := flags.Bool("verbose", false,
		"with --store, print one line for each citation the dangling-citation counter counted")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(errOut, "census: unexpected argument %q; the flags are --store, --sizing and --verbose\n", flags.Arg(0))
		return 2
	}
	if *sizing && !*storeSide {
		fmt.Fprintln(errOut, "census: --sizing is the growth pass of the store census; run it as `census --store --sizing`")
		return 2
	}
	if *verbose && !*storeSide {
		fmt.Fprintln(errOut, "census: --verbose lists the citations the store census counts; run it as `census --store --verbose`")
		return 2
	}
	if !*storeSide {
		fmt.Fprintln(errOut, "census: the pre-deploy migration census was removed. --store is the graph store census")
		return 2
	}
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(errOut, "census: DATABASE_URL is required")
		return 2
	}
	return storeCensus(ctx, databaseURL, *sizing, *verbose, out, errOut)
}

func storeCensus(ctx context.Context, databaseURL string, sizing, verbose bool, out, errOut io.Writer) int {
	report, err := graphcensus.StoreCensus(ctx, databaseURL, sizing, docs.ReturnDeclined)
	if err != nil {
		writeCensusFailure(errOut, err)
		return 2
	}
	// kept for one release: decisions-documents-fn
	if !report.Absent {
		decisions, err := readDecisionsCensus(ctx, databaseURL)
		if err != nil {
			writeCensusFailure(errOut, err)
			return 2
		}
		report.Decisions = &decisions
	}
	if verbose {
		report.WriteVerbose(out)
	} else {
		report.Write(out)
	}
	if report.Refused() {
		return 1
	}
	return 0
}

// carries says whether this build holds each migration that args name by version, without a database.
func carries(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errOut, "carries: name at least one migration version, such as 20261224003158")
		return 2
	}
	versions := make([]int, len(args))
	for i, arg := range args {
		version, err := strconv.Atoi(arg)
		if err != nil {
			fmt.Fprintf(errOut, "carries: %q is not a migration version\n", arg)
			return 2
		}
		versions[i] = version
	}
	missing, err := store.Missing(versions...)
	if err != nil {
		fmt.Fprintf(errOut, "carries: %v\n", err)
		return 2
	}
	for _, version := range missing {
		fmt.Fprintf(out, "carries: this build has no migration %d\n", version)
	}
	if len(missing) > 0 {
		return 1
	}
	fmt.Fprintf(out, "carries: this build has each of the %d migrations named\n", len(versions))
	return 0
}

func versions(ctx context.Context, databaseURL string, out, errOut io.Writer) int {
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(errOut, "versions: DATABASE_URL is required")
		return 2
	}
	check, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(errOut, "versions: %v\n", err)
		return 2
	}
	check.Write(out)
	if !check.OK() {
		return 1
	}
	return 0
}

// kept for one release: decisions-documents-fn
const decisionsCensusApplicationName = "envoy-dispatch census --store"

// kept for one release: decisions-documents-fn
func readDecisionsCensus(ctx context.Context, databaseURL string) (graphcensus.DecisionsCensus, error) {
	conn, err := store.Connect(ctx, databaseURL, decisionsCensusApplicationName)
	if err != nil {
		return graphcensus.DecisionsCensus{}, fmt.Errorf("connect for the decisions census: %w", err)
	}
	defer conn.Close(context.Background())
	tx, err := store.SnapshotOn(ctx, conn)
	if err != nil {
		return graphcensus.DecisionsCensus{}, fmt.Errorf("open the decisions census snapshot: %w", err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		return graphcensus.DecisionsCensus{}, fmt.Errorf("turn statement_timeout off for the decisions census snapshot: %w", err)
	}
	return docs.ReadDecisionsCensus(ctx, tx)
}

func writeCensusFailure(errOut io.Writer, err error) {
	message := err.Error()
	if !strings.HasPrefix(message, "census: ") {
		message = "census: " + message
	}
	fmt.Fprintln(errOut, message)
}
