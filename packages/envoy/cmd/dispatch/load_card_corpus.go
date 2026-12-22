package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// loadCardCorpusUsage is what `envoy-dispatch load-card-corpus` prints for -h and a usage error.
const loadCardCorpusUsage = `usage: envoy-dispatch load-card-corpus <plan.jsonl>

Writes the corpus packages/envoy/scripts/card-questions.sh read from production into the
database DATABASE_URL names, in one transaction. The plan, which card_questions.py load-plan
writes, holds one JSON object a line, in the order they are written:

  {"sql": "<statement>"}   one insert, update or delete, run as written inside the plan's
                           transaction once Postgres has explained it, which runs nothing: a
                           step it will not explain (COPY, transaction control, DDL other than
                           CREATE TABLE AS and CREATE MATERIALIZED VIEW AS, SET, TRUNCATE,
                           ANALYZE, more than one statement) is refused before it runs; a step of
                           another kind, those two among them, runs and is then refused
  {"version": {"artifact_id": ..., "number": ..., "markdown": ..., "created_at": ...}}
                           a document version, written through the version accessor's writer
                           with that number and time and the schema version its text needs;
                           the plan's statements write no version and no form row themselves

It migrates the database first and installs the store's block schema, as the server does at boot.

A refused load leaves none of the plan's rows, though a sequence a step moved keeps its value, as it
does in any rolled-back transaction. These checks guard the harness's own plan, not SQL written to
evade them.

Exit 0 when the whole plan was written, and for -h or --help; 1 when a step failed with the
server's own error or was refused, or the check of the version tables refused the load (the plan's
statements wrote them, or the server counts no writes), naming why, and nothing of the plan is
written; 2 when it could not run (no plan, or more than one; a plan it cannot read, or with a key
it does not know or a step that is not one statement or one version; no DATABASE_URL; a database it
could not open, migrate, install the block schema into or begin the load on), and nothing of the
plan is written; 3 when the database may hold part or all of the plan, because the commit failed or
a step failed with an error that is not the server's answer, such as a reply that never came. The
code is the load's outcome whether or not the command could write its report.
`

// loadPlanStep is one line of a load plan: a statement (SQL) or a document version (Version),
// never both.
type loadPlanStep struct {
	SQL     *string          `json:"sql"`
	Version *loadPlanVersion `json:"version"`
}

// loadPlanVersion is a document version of the corpus: its document and number as production
// numbered it, its text, and the time the harness read it, which the version records as its own.
type loadPlanVersion struct {
	ArtifactID string `json:"artifact_id"`
	Number     int    `json:"number"`
	Markdown   string `json:"markdown"`
	CreatedAt  string `json:"created_at"`
}

// loadCardCorpus is `envoy-dispatch load-card-corpus`, the card harness's load: it writes a
// production slice into a local database with each document version going through the accessor's
// writer (dispatchversions.Insert), so each version has its form row with the schema version its
// text needs, as a version this build writes has. The plan is read whole before the database is
// opened, so a plan it cannot read migrates nothing.
func loadCardCorpus(ctx context.Context, args []string, databaseURL string, out, errOut io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		return loadCardCorpusSays(out, 0, "%s", loadCardCorpusUsage)
	}
	if len(args) != 1 {
		return loadCardCorpusSays(errOut, 2, "load-card-corpus: name one plan\n\n%s", loadCardCorpusUsage)
	}
	steps, err := readLoadPlan(args[0])
	if err != nil {
		return loadCardCorpusSays(errOut, 2, "load-card-corpus: %v\n", err)
	}
	database, ok := openMigrated(ctx, "load-card-corpus", databaseURL, errOut)
	if !ok {
		return 2
	}
	defer database.Pool.Close()
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return loadCardCorpusSays(errOut, 2, "load-card-corpus: begin the load: %v\n", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	statements, versions, err := runLoadPlan(ctx, tx, steps)
	switch {
	case errors.Is(err, errLoadMayBeWritten):
		return loadCardCorpusSays(errOut, 3, "load-card-corpus: %v\n", err)
	case err != nil:
		return loadCardCorpusSays(errOut, 1, "load-card-corpus: %v; nothing of the plan is written\n", err)
	}
	return loadCardCorpusSays(out, 0, "load-card-corpus: statements=%d versions=%d, in one transaction\n", statements, versions)
}

// loadCardCorpusSays writes the command's report on w and answers code, the load's outcome, which
// a report it could not write does not change.
func loadCardCorpusSays(w io.Writer, code int, format string, args ...any) int {
	_, _ = fmt.Fprintf(w, format, args...)
	return code
}

// errLoadMayBeWritten parts a load the database may hold part of (exit 3) from one that wrote
// nothing (exit 1).
var errLoadMayBeWritten = errors.New("the database may hold part or all of the plan")

// readLoadPlan reads the plan at path, refusing a key no step has, so a plan written with another
// key fails here rather than writing a zero value, and a step that is neither a statement nor a
// version, or both.
func readLoadPlan(path string) ([]loadPlanStep, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read the plan: %w", err)
	}
	defer func() { _ = file.Close() }()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var steps []loadPlanStep
	for {
		var step loadPlanStep
		if err := decoder.Decode(&step); errors.Is(err, io.EOF) {
			return steps, nil
		} else if err != nil {
			return nil, fmt.Errorf("read step %d of the plan: %w", len(steps)+1, err)
		}
		if (step.SQL == nil) == (step.Version == nil) {
			return nil, fmt.Errorf("step %d of the plan is neither one statement nor one version", len(steps)+1)
		}
		if step.SQL != nil && strings.TrimSpace(*step.SQL) == "" {
			return nil, fmt.Errorf("step %d of the plan is an empty statement", len(steps)+1)
		}
		steps = append(steps, step)
	}
}

// runLoadPlan runs steps in order in tx and commits it, answering how many statements and versions
// it wrote.
func runLoadPlan(ctx context.Context, tx pgx.Tx, steps []loadPlanStep) (int, int, error) {
	statements, versions := 0, 0
	for index, step := range steps {
		if step.SQL != nil {
			if err := runLoadStatement(ctx, tx, *step.SQL); err != nil {
				return 0, 0, fmt.Errorf("step %d, a statement: %w", index+1, err)
			}
			statements++
			continue
		}
		version := step.Version
		statement, args, err := dispatchversions.Insert(dispatchversions.InsertParams{
			Columns:       `artifact_id, number, created_at`,
			Values:        `$1::uuid, $2, $3::timestamptz`,
			Args:          []any{version.ArtifactID, version.Number, version.CreatedAt},
			Markdown:      version.Markdown,
			SchemaVersion: loadedSchemaVersion(version.Markdown),
		})
		if err != nil {
			return 0, 0, fmt.Errorf("step %d, version %d of %s: %w", index+1, version.Number, version.ArtifactID, err)
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			return 0, 0, fmt.Errorf("step %d, version %d of %s: %w", index+1, version.Number, version.ArtifactID, stepFailed(err))
		}
		versions++
	}
	if err := dispatchversions.CheckTransactionInserts(ctx, tx, versions); err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit the load: %w: %w", err, errLoadMayBeWritten)
	}
	return statements, versions, nil
}

// stepFailed is the error of a step that failed. The server's own answer (a *pgconn.PgError) leaves
// the plan's transaction aborted, and the store's refusal of transaction control
// (store.TransactionControlError) sends nothing, so nothing of the plan is written; any other
// error, such as a reply that never came, leaves unknown whether the step, a commit perhaps, took
// effect.
func stepFailed(err error) error {
	var answered *pgconn.PgError
	var control *store.TransactionControlError
	if errors.As(err, &answered) || errors.As(err, &control) {
		return err
	}
	return fmt.Errorf("%w: %w", err, errLoadMayBeWritten)
}

// runLoadStatement runs one statement of the plan in tx. Its EXPLAIN and the statement itself each
// go through the extended protocol with no parameter (execOneStatement), so Postgres reads each as
// written and refuses more than one command, such as `explain insert ...; insert ...`: pgx's own
// Exec sends a statement with no argument through the simple protocol, which runs every command in
// it. The store's transaction refuses a text that holds transaction control, such as `insert ...;
// commit`, before sending it. The EXPLAIN's option list turns ANALYZE off and keeps a step that
// begins with analyze from making it an EXPLAIN ANALYZE, which runs the statement: after an option
// list Postgres's grammar takes only a statement it can explain. That grammar explains only
// queries, DML, DECLARE, EXECUTE, CREATE TABLE AS and CREATE MATERIALIZED VIEW AS, so the EXPLAIN
// refuses before it runs a COPY, which would wait for copy data the extended protocol's reader
// never sends, and transaction control, other DDL, SET and TRUNCATE. Of what it explains, a
// statement whose tag is not an insert, an update or a delete is refused after it runs, inside the
// transaction the load then rolls back: dispatchversions.CheckTransactionInserts holds only for
// those three. A statement that still ended the transaction, as no explainable one does, may have
// committed the steps before it; a chained COMMIT or ROLLBACK leaves a new transaction open, so its
// tag counts as an end too.
func runLoadStatement(ctx context.Context, tx pgx.Tx, sql string) error {
	if _, err := execOneStatement(ctx, tx, "explain (analyze false) "+sql); err != nil {
		return fmt.Errorf("its explain failed, so it did not run: %w", stepFailed(err))
	}
	tag, err := execOneStatement(ctx, tx, sql)
	if err != nil {
		return stepFailed(err)
	}
	if store.TxStatus(tx) != 'T' || tag.String() == "COMMIT" || tag.String() == "ROLLBACK" {
		return fmt.Errorf("%s ended the plan's transaction: %w", tag, errLoadMayBeWritten)
	}
	if !tag.Insert() && !tag.Update() && !tag.Delete() {
		return fmt.Errorf("%s is not an insert, an update or a delete", tag)
	}
	return nil
}

// execOneStatement sends sql in tx as one statement of the extended protocol with no parameter and
// answers its command tag. pgx's Query sends it so in pgx.QueryExecModeExec, where pgx's Exec would
// send a statement with no argument through the simple protocol, and the store's Query classes,
// refuses and records it as it does any statement.
func execOneStatement(ctx context.Context, tx pgx.Tx, sql string) (pgconn.CommandTag, error) {
	rows, err := tx.Query(ctx, sql, pgx.QueryExecModeExec)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	rows.Close()
	return rows.CommandTag(), rows.Err()
}

// loadedSchemaVersion is the schema version a loaded version records, taken from its own text as
// the server's seed of a stored version takes it (docs.Service.SeedStoredVersionForTest): that of
// the tree markdown parses to (pmdoc.DocumentSince), or, where it does not parse, this build's own
// (pmdoc.SchemaVersion).
func loadedSchemaVersion(markdown string) int {
	if tree, err := pmdoc.ParseRendering(markdown); err == nil {
		return pmdoc.DocumentSince(tree)
	}
	return pmdoc.SchemaVersion()
}
