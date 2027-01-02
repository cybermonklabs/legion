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

const compareEditorCodeUsage = `usage: envoy-dispatch compare-editor-code [--database-url <url>] [--seed <n>] [--small-texts <n>] [--limit <n>] [--after <position>] [--rest <n>]

Reads the latest and each approved version of each document, and comments and questions drawn by the
seed, with the server's Go code and with the document editor's own code, and compares what both read
and write. Over every version, comment and question and not over the drawn ones, it also counts in how
many of them the two find different question blocks, and how these are written, and, in the latest
versions, how many paragraphs, headings and table cells from 4 KiB the editor's code writes as they
stand. It writes JSON lines of what it found: counts, kinds, times and sizes, and never a text or an
id. It exits 0 only when it read everything and found no difference that is not on the list.

It reads on one connection, in short read-only transactions, and rests after each. It writes nothing to
the database, so it can read a replica, and reads a page again that a replica cancels. It stops when the
pages take more than three times as long as the first ones. At least once a minute it writes what it has
found so far, and then a position. To go on after a stop, give the same seed and the last position: the
counts of that run come on top of the ones before the position.

Without --database-url and DATABASE_URL it connects as libpq does, by PGHOST, PGUSER, PGPASSFILE and
the like. Its login must be the role that owns the tables or one with BYPASSRLS: it refuses one that a
row policy holds, since a policy leaves rows out of an answer without an error.
`

const comparedStatementTimeout = time.Minute

func compareEditorCode(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	editor, err := commandDocumentCodec(ctx, true)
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
	url := flags.String("database-url", "", "the database to read; DATABASE_URL where it is left out")
	var options stored.Options
	flags.Int64Var(&options.Seed, "seed", rand.Int64N(1<<53), "what decides the order of the texts; an earlier run's seed gives the same order again")
	flags.IntVar(&options.SmallTexts, "small-texts", 10000, "how many comments and questions must be compared")
	flags.IntVar(&options.Limit, "limit", 0, "for a trial: read at most this many documents and this many small texts; 0 is each one")
	flags.TextVar(&options.After, "after", stored.Position{}, "go on after this position of an earlier run with the same seed")
	flags.IntVar(&options.Rest, "rest", 1, "after each transaction, read nothing for this many times as long as it took")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	seeded := false
	flags.Visit(func(given *flag.Flag) { seeded = seeded || given.Name == "seed" })
	if flags.NArg() > 0 || options.Limit < 0 || options.SmallTexts < 1 || options.Rest < 1 || options.After != (stored.Position{}) && !seeded {
		fmt.Fprintf(stderr, "compare-editor-code: it takes flags alone, --limit from 0, --small-texts and --rest from 1, and --after only with the --seed of the run that wrote the position\n")
		return 2
	}
	if options.Limit > 0 {
		options.SmallTexts = min(options.Limit, options.SmallTexts)
	}
	if *url != "" {
		databaseURL = *url
	}
	lines := json.NewEncoder(stdout)
	printPart := func(part string, found any) error {
		return lines.Encode(struct {
			Part  string `json:"part"`
			Found any    `json:"found"`
		}{part, found})
	}
	err := printPart("asked", map[string]any{"seed": options.Seed, "limit": options.Limit, "smallTexts": options.SmallTexts, "after": options.After})
	var failures []string
	if err == nil {
		failures, err = compareDatabase(ctx, databaseURL, stored.Comparison{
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
	return comparison.Run(ctx, func(ctx context.Context) (pgx.Tx, error) {
		tx, err := conn.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true)`, strconv.FormatInt(comparedStatementTimeout.Milliseconds(), 10)); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("bound each statement: %w", err)
		}
		return tx, nil
	})
}
