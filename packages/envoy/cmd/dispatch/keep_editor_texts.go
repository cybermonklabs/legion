package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/editortexts"
	"github.com/sjawhar/envoy/internal/dispatch/pagedread"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const keepEditorTextsUsage = `usage: envoy-dispatch keep-editor-texts [--after <document id>] [--limit <n>] [--rest <n>]

Reads the newest version of each document that has a long paragraph with the document editor's own code,
and keeps a hash of each such paragraph that this code writes as it stands. The server then reads a
change inside one of them without the rest of the paragraph. Run it once before the server writes
documents with the editor's code, and again after a release with another version of that code.

It changes no document and makes no version: it writes to document_editor_texts alone. It can run beside
a server and more than once. It reads in short transactions, rests after each, and stops when the pages
take more than three times as long as the first ones. After each page it writes a JSON line of counts
with the last document it finished: to go on after a stop, give that document as --after. It connects by
DATABASE_URL, as the role that owns the tables.
`

const keptStatementTimeout = time.Minute

func keepEditorTexts(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	codec, err := commandDocumentCodec(ctx, true)
	if errors.Is(err, errNoEditorCode) {
		fmt.Fprintln(stderr, "keep-editor-texts: this build does not hold the document editor's code")
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "keep-editor-texts: start the document editor's code: %v\n", err)
		return 1
	}
	return keepTextsOf(ctx, codec, args, databaseURL, stdout, stderr)
}

func keepTextsOf(ctx context.Context, codec doctext.Codec, args []string, databaseURL string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("keep-editor-texts", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, keepEditorTextsUsage); flags.PrintDefaults() }
	var after uuid.UUID
	flags.TextVar(&after, "after", uuid.Nil, "go on after this document of an earlier run")
	limit := flags.Int("limit", 0, "for a trial: look at most at this many documents; 0 is each one")
	rest := flags.Int("rest", 1, "after each page, read nothing for this many times as long as it took")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 || *limit < 0 || *rest < 1 {
		fmt.Fprintln(stderr, "keep-editor-texts: it takes flags alone, --limit from 0 and --rest from 1")
		return 2
	}
	database, ok := openMigrated(ctx, "keep-editor-texts", databaseURL, stderr)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	fill := editortexts.Fill{
		Codec: codec, Limit: *limit, Begin: database.Pool.Begin,
		Pages: &pagedread.Reader{Clock: clock.Real(), Rest: *rest, Begin: func(ctx context.Context) (pgx.Tx, error) {
			return beginBoundedRead(ctx, database.Pool, keptStatementTimeout)
		}},
	}
	lines := json.NewEncoder(stdout)
	if err := fill.Run(ctx, after.String(), func(filled editortexts.Filled) error { return lines.Encode(filled) }); err != nil {
		fmt.Fprintf(stderr, "keep-editor-texts: it did not look at every document: %v\n", err)
		return 1
	}
	return 0
}

func beginBoundedRead(ctx context.Context, pool *store.Pool, statement time.Duration) (pgx.Tx, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true)`, strconv.FormatInt(statement.Milliseconds(), 10)); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("bound each statement: %w", err)
	}
	return tx, nil
}
