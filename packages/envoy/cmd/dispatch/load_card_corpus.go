package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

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

  {"sql": "<statement>"}   one statement, run as written
  {"version": {"artifact_id": ..., "number": ..., "markdown": ..., "created_at": ...}}
                           a document version, written through the version accessor's writer
                           with that number and time and the schema version its text needs

It migrates the database first and installs the store's block schema, as the server does at boot.

Exit 0 when the whole plan was written; 1 when a step failed, naming it, and nothing of the plan
is written, or when its own output could not be written; 2 when it could not run (no plan, a plan
it cannot read or holding a key it does not know, no DATABASE_URL, a database it could not open or
migrate).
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
	statements, versions, err := runLoadPlan(poolguard.WithTransactionTracking(ctx), database, steps)
	if err != nil {
		return loadCardCorpusSays(errOut, 1, "load-card-corpus: %v; nothing of the plan is written\n", err)
	}
	return loadCardCorpusSays(out, 0, "load-card-corpus: statements=%d versions=%d, in one transaction\n", statements, versions)
}

// loadCardCorpusSays writes the command's output and answers code, or 1 where the write fails,
// since what the command prints is its whole report.
func loadCardCorpusSays(w io.Writer, code int, format string, args ...any) int {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return 1
	}
	return code
}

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

// runLoadPlan runs steps in order in one transaction and commits it, answering how many statements
// and versions it wrote. A statement is sent with no argument, so Postgres reads it as written.
func runLoadPlan(ctx context.Context, database *store.Store, steps []loadPlanStep) (int, int, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("begin the load: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	statements, versions := 0, 0
	for index, step := range steps {
		if step.SQL != nil {
			if _, err := tx.Exec(ctx, *step.SQL); err != nil {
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
			return 0, 0, fmt.Errorf("step %d, version %d of %s: %w", index+1, version.Number, version.ArtifactID, err)
		}
		versions++
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit the load: %w", err)
	}
	return statements, versions, nil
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
