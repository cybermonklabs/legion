package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
	issueLists := flags.Bool("issue-lists", false,
		"compare the two tables that issue lists read, issue_resolved and priority_members, with what the issues say")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(errOut, "census: unexpected argument %q; the flags are --store, --sizing, --verbose and --issue-lists\n", flags.Arg(0))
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
	if *storeSide && *issueLists {
		_, _ = fmt.Fprintln(errOut, "census: --store and --issue-lists are two censuses; run one at a time")
		return 2
	}
	if !*storeSide && !*issueLists {
		_, _ = fmt.Fprintln(errOut, "census: the pre-deploy migration census was removed. --store is the graph store census, and --issue-lists that of the tables issue lists read")
		return 2
	}
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(errOut, "census: DATABASE_URL is required")
		return 2
	}
	if *issueLists {
		return issueListsCensus(ctx, databaseURL, out, errOut)
	}
	return storeCensus(ctx, databaseURL, *sizing, *verbose, out, errOut)
}

func issueListsCensus(ctx context.Context, databaseURL string, out, errOut io.Writer) int {
	conn, err := store.Connect(ctx, databaseURL, "envoy-dispatch census --issue-lists")
	if err != nil {
		writeCensusFailure(errOut, err)
		return 2
	}
	defer func() { _ = conn.Close(context.Background()) }()
	resolved, err := graphcensus.CensusIssueResolved(ctx, conn)
	if err != nil {
		writeCensusFailure(errOut, err)
		return 2
	}
	resolved.Write(out)
	members, err := graphcensus.CensusPriorityMembers(ctx, conn)
	if err != nil {
		writeCensusFailure(errOut, err)
		return 2
	}
	members.Write(out)
	if !resolved.Equal() || !members.Equal() {
		return 1
	}
	return 0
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
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return graphcensus.DecisionsCensus{}, fmt.Errorf("open the decisions census snapshot: %w", err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		return graphcensus.DecisionsCensus{}, fmt.Errorf("turn statement_timeout off for the decisions census snapshot: %w", err)
	}
	if err := store.AllowIdle(ctx, tx, store.CommandReadIdle); err != nil {
		return graphcensus.DecisionsCensus{}, err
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
