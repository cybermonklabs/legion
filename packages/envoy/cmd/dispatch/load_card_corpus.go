package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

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

A saved SQL plan can fail after a migration drops, renames or changes a table or column. Schema-migration checks protect operational SQL producers in the compared source revisions, not saved plans of any age or origin. Regenerate the plan from the current producer before loading it.

Schema-migration checks assume the PostgreSQL tools shipped with Dispatch. If you use a custom image or a wrapper, these checks do not protect it from schema changes. A migration can break its database operations.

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

type loadPlanStep struct {
	SQL     *string          `json:"sql"`
	Version *loadPlanVersion `json:"version"`
}

type loadPlanVersion struct {
	ArtifactID string `json:"artifact_id"`
	Number     int    `json:"number"`
	Markdown   string `json:"markdown"`
	CreatedAt  string `json:"created_at"`
}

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

func loadCardCorpusSays(w io.Writer, code int, format string, args ...any) int {
	_, _ = fmt.Fprintf(w, format, args...)
	return code
}

var errLoadMayBeWritten = errors.New("the database may hold part or all of the plan")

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

func runLoadPlan(ctx context.Context, tx pgx.Tx, steps []loadPlanStep) (int, int, error) {
	statements, versions := 0, 0
	added := make(map[string]int)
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
		if earliest, ok := added[version.ArtifactID]; !ok || version.Number < earliest {
			added[version.ArtifactID] = version.Number
		}
	}
	if err := dispatchversions.CheckTransactionInserts(ctx, tx, versions); err != nil {
		return 0, 0, err
	}
	for _, id := range slices.Sorted(maps.Keys(added)) {
		if err := fillLoadedTaskRunStarts(ctx, tx, id, added[id]); err != nil {
			return 0, 0, fmt.Errorf("record task run starts of loaded document %s: %w", id, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit the load: %w: %w", err, errLoadMayBeWritten)
	}
	return statements, versions, nil
}

func fillLoadedTaskRunStarts(ctx context.Context, tx pgx.Tx, artifactID string, first int) error {
	plans, err := dispatchversions.FindTaskRunPlanHistories(ctx, tx, artifactID, true)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		update public.artifact_version_forms f set task_run_starts = null
		from artifact_versions v
		where v.artifact_id = $1 and v.number >= $2 and f.version_id = v.id and f.task_run_starts is not null`,
		artifactID, first); err != nil {
		return err
	}
	var after dispatchversions.TaskRunStartsCursor
	for {
		var unreadablePrefix []int
		deferUnreadable := func(version dispatchversions.TaskRunStartsCursor, _ error) {
			if version.Number < first {
				unreadablePrefix = append(unreadablePrefix, version.Number)
			}
		}
		next, _, err := dispatchversions.FillTaskRunStartsBatch(ctx, tx, after, artifactID, plans, deferUnreadable)
		if err != nil || next.ArtifactID == "" {
			return err
		}
		if len(unreadablePrefix) != 0 {
			if _, err := tx.Exec(ctx, `
				update public.artifact_version_forms f set task_run_starts = null
				from artifact_versions v
				where v.artifact_id = $1 and v.number = any($2::integer[]) and f.version_id = v.id and f.task_run_starts is not null`,
				artifactID, unreadablePrefix); err != nil {
				return err
			}
		}
		after = next
	}
}

func stepFailed(err error) error {
	var answered *pgconn.PgError
	var control *store.TransactionControlError
	if errors.As(err, &answered) || errors.As(err, &control) {
		return err
	}
	return fmt.Errorf("%w: %w", err, errLoadMayBeWritten)
}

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

func execOneStatement(ctx context.Context, tx pgx.Tx, sql string) (pgconn.CommandTag, error) {
	rows, err := tx.Query(ctx, sql, pgx.QueryExecModeExec)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	rows.Close()
	return rows.CommandTag(), rows.Err()
}

func loadedSchemaVersion(markdown string) int {
	if tree, err := pmdoc.ParseRendering(markdown); err == nil {
		return pmdoc.DocumentSince(tree)
	}
	return pmdoc.SchemaVersion()
}
