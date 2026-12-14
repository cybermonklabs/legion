package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	versioncensus "github.com/sjawhar/envoy/internal/dispatch/census"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// census is `envoy-dispatch census --store` and `envoy-dispatch census --versions`, reading
// DATABASE_URL and writing nothing:
//
//   - `--store`, the node and tuple store held against the tables that project it
//     (graphcensus.StoreCensus), in both directions and for every kind, refusing a kind it
//     checked no row of but a tie kind of decisions, readings and asks that holds no row and no
//     node; with the store-only lines of copied_from and moved_to, which no table projects,
//     refusing a far end of either that does not resolve; with the dangling-citation counter's
//     line and the collision census over the restore's work (graphcensus.StoreReport's Dangling,
//     CollisionsOf); and with what the decisions step's third phase still owes
//     (graphcensus.DecisionsCensus:
//     the decisions documents, their unconverted sections and the specs whose answered asks left
//     them), none of which refuses. `--verbose` adds one line for each citation the counter
//     counted.
//   - `--store --sizing`, that census and the growth pass after it: what the database is
//     written at, what every table this branch's migrations touch holds now, and where
//     graph_tuples and graph_nodes reach in a year. The growth pass refuses nothing, so this form
//     refuses only where the store census does. The growth pass counts only tables that exist
//     before this branch's first migration, so it runs on a database the store does not exist in
//     yet, where the census says so and passes on the growth pass alone; where the store exists
//     it also reads the store's type nodes, so that it parses each version against the block
//     schema the store declares.
//   - `--versions`, the version census (versionCensus), a census of its own that no store flag
//     goes with.
//
// The store census keeps the one exit convention: 0 when nothing refuses, 1 when the report
// refuses (every reason is in the report), 2 when the census could not be taken (errOut says
// why). The version census refuses nothing: 0 when it read, whatever it found owed or could not
// read, 2 when it could not read. Each prints counts, sizes, versions, file names, digests, node
// addresses, session metadata and SQLSTATEs only; no row leaves the database.
func census(ctx context.Context, args []string, databaseURL string, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("census", flag.ContinueOnError)
	flags.SetOutput(errOut)
	storeSide := flags.Bool("store", false,
		"census the graph's node and tuple store against the tables that project it")
	sizing := flags.Bool("sizing", false,
		"with --store, add the growth pass: the write rate, each table's size, and a year's projection")
	verbose := flags.Bool("verbose", false,
		"with --store, print one line for each citation the dangling-citation counter counted")
	versionsSide := flags.Bool("versions", false,
		"census each document's versions and decision Keeps against their capture records, by identity and with no text")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(errOut, "census: unexpected argument %q; the flags are --store, --sizing, --verbose and --versions\n", flags.Arg(0))
		return 2
	}
	if *versionsSide && (*storeSide || *sizing || *verbose) {
		fmt.Fprintln(errOut, "census: --versions is a census of its own and takes none of --store, --sizing and --verbose; run it as `census --versions`")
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
	if !*storeSide && !*versionsSide {
		fmt.Fprintln(errOut, "census: the pre-deploy migration census was removed. --store is the graph store census")
		return 2
	}
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(errOut, "census: DATABASE_URL is required")
		return 2
	}
	if *versionsSide {
		return versionCensus(ctx, databaseURL, out, errOut)
	}
	return storeCensus(ctx, databaseURL, *sizing, *verbose, out, errOut)
}

// storeCensus runs `census --store`: it migrates nothing and writes nothing, reading one
// read-only snapshot of its own. verbose prints each citation the dangling-citation counter counted,
// whose returning set holds the returns the restore makes, judged by the restore's own test of a
// person's removal (docs.ReturnDeclined), which graphcensus cannot read itself.
// Beside the store's lines it prints what the decisions step's third phase still owes
// (graphcensus.DecisionsCensus), which docs reads in a read-only snapshot of its own, since only
// docs reads a decisions document's sections; it refuses nothing.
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

// versionCensusPageRead is how long each page of `census --versions` reads: its document reads end
// 5 s after it starts, so no document's transaction runs longer (versioncensus.ReadPage).
const versionCensusPageRead = 5 * time.Second

// versionCensus runs `census --versions`: it walks every document a page at a time
// (versioncensus.ReadPage), each document in a read-only snapshot of its own, printing each page's
// identity lines (versioncensus.WriteReport) and then the walk's totals (versioncensus.WriteTotals).
// A document a page's read cut while it was that page's first is printed unknown and counted
// apart, and the walk moves past it. On errOut it logs one line for each document a page read
// (logCensusReads). It exits 0 once the walk has passed every document, and 2 where it could not
// read (errOut says why).
func versionCensus(ctx context.Context, databaseURL string, out, errOut io.Writer) int {
	reads := slog.New(slog.NewTextHandler(errOut, nil))
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		writeCensusFailure(errOut, fmt.Errorf("open the database: %w", err))
		return 2
	}
	defer database.Pool.Close()
	ctx = store.WithTransactionTracking(ctx)
	var totals versioncensus.Totals
	after := ""
	for {
		pageCtx, cancel := context.WithTimeout(ctx, versionCensusPageRead)
		page, err := versioncensus.ReadPage(pageCtx, database, after, versionCensusPageSize)
		cancel()
		if err != nil {
			writeCensusFailure(errOut, err)
			return 2
		}
		logCensusReads(reads, page)
		if err := versioncensus.WriteReport(out, page); err != nil {
			writeCensusFailure(errOut, fmt.Errorf("write the report: %w", err))
			return 2
		}
		totals.Add(page)
		if page.Complete {
			break
		}
		after = page.Next
	}
	if err := versioncensus.WriteTotals(out, totals); err != nil {
		writeCensusFailure(errOut, fmt.Errorf("write the report: %w", err))
		return 2
	}
	return 0
}

// versionCensusReadMessage is the message of the line `census --versions` logs for each document a
// page read.
const versionCensusReadMessage = "dispatch: the version census read a document"

// logCensusReads logs one line for each document page read: its id and its read transaction's
// start and commit, on the wall clock and in the form the capture visits log their batches in, or
// the start and why the read was cut. No line holds document text. A run that writes beside the
// census reads from it whether one document's read overlapped a write, and how long it took.
func logCensusReads(logger *slog.Logger, page versioncensus.ReportPage) {
	for _, o := range page.Observations {
		if o.Unknown != "" {
			logger.Info(versionCensusReadMessage, "artifact_id", o.ArtifactID, "started_at", o.Started, "unknown", string(o.Unknown))
			continue
		}
		logger.Info(versionCensusReadMessage, "artifact_id", o.ArtifactID, "started_at", o.Started, "committed_at", o.Committed)
	}
}

// versions is `envoy-dispatch versions`: what schema_migrations, on the database DATABASE_URL
// names, records of each version against the migrations this binary embeds, and what this
// binary's next boot would do with each row (store.CheckVersions), written to out. It reads in a
// read-only transaction and migrates nothing, so a deployment runs it, as a one-off task of the
// image it means to roll out, before it rolls the service. Exit 0 when every recorded version has
// a file of this image and the next boot refuses none, 1 when one has no file, a row would be
// refused or the table records nothing, 2 when the check could not be taken (errOut says why).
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

// readDecisionsCensus reads what the decisions step's third phase still owes
// (docs.ReadDecisionsCensus) in a read-only snapshot on a connection of its own.
//
// kept for one release: decisions-documents-fn
func readDecisionsCensus(ctx context.Context, databaseURL string) (graphcensus.DecisionsCensus, error) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return graphcensus.DecisionsCensus{}, fmt.Errorf("connect for the decisions census: %w", err)
	}
	defer conn.Close(context.Background())
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return graphcensus.DecisionsCensus{}, fmt.Errorf("open the decisions census snapshot: %w", err)
	}
	defer tx.Rollback(context.Background())
	return docs.ReadDecisionsCensus(ctx, tx)
}

// writeCensusFailure prints why a census could not be taken, under the one label every form of
// the command reports under.
func writeCensusFailure(errOut io.Writer, err error) {
	message := err.Error()
	if !strings.HasPrefix(message, "census: ") {
		message = "census: " + message
	}
	fmt.Fprintln(errOut, message)
}
