package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare/stored"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const compareEditorCodeUsage = `usage: envoy-dispatch compare-editor-code [--database-url <url>] [--limit <n>] [--small-texts <n>] [--seed <n>] [--timeout <duration>]

Reads the latest and each approved version of each document, and comments and questions drawn by the
seed, with the server's Go code and with the document editor's own code, and compares what both read
and write. It writes one JSON line for each part of what it found: counts, kinds, times and sizes, and
never a text or an id. It exits 0 only when it read all that it was asked for and found no difference
that is not on the list.

It reads on one connection, in one read-only transaction. Without --database-url and DATABASE_URL it
connects as libpq does, by PGHOST, PGUSER, PGPASSFILE and the like.
`

const comparedStatementTimeout = 5 * time.Minute

func compareEditorCode(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	editor, err := documentCodec(true)
	if errors.Is(err, errNoEditorCode) {
		fmt.Fprintln(stderr, "compare-editor-code: this build does not hold the document editor's code, so it has nothing to compare the server's with")
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "compare-editor-code: start the document editor's code: %v\n", err)
		return 1
	}
	return compareCopies(ctx, editor, args, env.get("DATABASE_URL"), stdout, stderr)
}

func compareCopies(ctx context.Context, editor doctext.Codec, args []string, databaseURL string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("compare-editor-code", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, compareEditorCodeUsage); flags.PrintDefaults() }
	url := flags.String("database-url", databaseURL, "the database to read; DATABASE_URL where it is left out")
	limit := flags.Int("limit", 0, "compare at most this many versions and this many small texts; 0 is every version")
	smallTexts := flags.Int("small-texts", 10000, "how many comments and questions must be compared")
	seed := flags.Int64("seed", rand.Int64(), "what the draw starts from; an earlier run's seed draws the same texts again")
	timeout := flags.Duration("timeout", 30*time.Minute, "when the run gives up")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 || *limit < 0 || *smallTexts < 1 || *timeout <= 0 {
		fmt.Fprintf(stderr, "compare-editor-code: it takes flags alone, --limit from 0, --small-texts from 1 and a --timeout above 0\n")
		return 2
	}
	options := stored.Options{Seed: *seed, Documents: *limit, SmallTexts: *smallTexts}
	if *limit > 0 {
		options.SmallTexts = min(*limit, *smallTexts)
	}
	ctx, cancel := clock.Real().WithTimeout(ctx, *timeout)
	defer cancel()
	lines := json.NewEncoder(stdout)
	printPart := func(part string, found any) error {
		return lines.Encode(struct {
			Part  string `json:"part"`
			Found any    `json:"found"`
		}{part, found})
	}
	err := printPart("asked", map[string]int64{"seed": *seed, "limit": int64(*limit), "smallTexts": int64(options.SmallTexts)})
	var failures []string
	if err == nil {
		failures, err = compareDatabase(ctx, *url, stored.Comparison{
			Documents: compare.Documents{Pmdoc: doctext.Go(), Editor: editor, Listed: compare.Spellings},
			Clock:     clock.Real(), Options: options, Print: printPart,
		})
	}
	if err == nil {
		err = printPart("result", map[string]any{"passed": len(failures) == 0, "failures": failures})
	}
	if err != nil {
		fmt.Fprintf(stderr, "compare-editor-code: it did not read everything: %v\n", err)
		return 1
	}
	if len(failures) > 0 {
		return 1
	}
	return 0
}

func compareDatabase(ctx context.Context, databaseURL string, comparison stored.Comparison) ([]string, error) {
	conn, err := store.ConnectSnapshots(ctx, databaseURL, "envoy-dispatch compare-editor-code")
	if err != nil {
		return nil, fmt.Errorf("connect to the database: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if err := schemanodes.InstallFromStore(poolguard.WithTransactionTracking(ctx), conn); err != nil {
		return nil, fmt.Errorf("install the block schema from the store: %w", err)
	}
	tx, err := conn.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin the read-only transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := boundSnapshot(ctx, tx); err != nil {
		return nil, err
	}
	return comparison.Run(ctx, tx)
}

func boundSnapshot(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true)`, strconv.FormatInt(comparedStatementTimeout.Milliseconds(), 10)); err != nil {
		return fmt.Errorf("bound each statement: %w", err)
	}
	return store.AllowIdle(ctx, tx, store.CommandReadIdle)
}
