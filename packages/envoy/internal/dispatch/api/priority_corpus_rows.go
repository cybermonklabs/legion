package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// seededWriter is the actor the bulk-written rows carry so they read as a person's writes.
const seededWriter = `{"kind":"user","id":"alice"}`

// The columns each bulk write names, in the order its rows carry them.
var (
	seededProjectColumns = []string{"key", "name", "default_assignee", "next_number", "created_at"}
	seededNodeColumns    = []string{
		"kind", "id", "supertag", "visibility", "state", "attributes", "made_at", "made_by", "source_event",
	}
	seededTupleColumns = []string{"from_kind", "from_id", "kind", "to_kind", "to_id", "at", "who", "source_event", "asserted"}
)

// copyCorpusRows fails if any row is missing: a short corpus is not the one the caller asked for.
func copyCorpusRows(ctx context.Context, database *store.Store, table string, columns []string, rows [][]any) error {
	if len(rows) == 0 {
		return nil
	}
	landed, err := database.Pool.CopyFrom(ctx, pgx.Identifier{table}, columns, pgx.CopyFromRows(rows))
	if err != nil {
		return fmt.Errorf("copy %d rows into %s: %w", len(rows), table, err)
	}
	if landed != int64(len(rows)) {
		return fmt.Errorf("%d of %d rows landed in %s", landed, len(rows), table)
	}
	return nil
}

// seededProject is one project row: its key, its default assignee, which every project names
// (20261111210103_projects_default_assignee_not_null) and which is alice, the seeded writer, and
// how many issues the seed writes under it, which is what `next_number` continues from.
func seededProject(key string, issues int, at time.Time) []any {
	return []any{key, key + " project", "alice", issues + 1, at}
}

// priorityCorpusNode builds a row with the same attributes and sort key as a stored priority.
func priorityCorpusNode(id, title, description, owner, rank string, at time.Time) ([]any, error) {
	attributes, err := json.Marshal(map[string]string{
		prioritystore.AttributeTitle:       title,
		prioritystore.AttributeDescription: description,
		prioritystore.AttributeOwner:       owner,
		prioritystore.AttributeRank:        rank,
	})
	if err != nil {
		return nil, fmt.Errorf("encode the attributes of %s: %w", id, err)
	}
	return []any{
		prioritystore.KindPriority, id, prioritystore.KindPriority, prioritystore.VisibilityProject,
		prioritystore.StateLive, string(attributes), at, seededWriter, prioritystore.NoEvent,
	}, nil
}

// seededAdvancesTuple is one asserted `advances` relation: the issue at the near end, the
// priority at the far end, as prioritystore.Advance writes it.
func seededAdvancesTuple(issueKey, priority string, at time.Time) []any {
	return []any{
		prioritystore.KindIssue, issueKey, prioritystore.RelationAdvances,
		prioritystore.KindPriority, priority, at, seededWriter, prioritystore.NoEvent, true,
	}
}

// retractedAdvancesTuple is the retraction of an `advances` relation, as prioritystore.Retract
// appends one: the relation's own row with asserted false. Written after the assertion, it is
// the newer of the pair, so the relation stands retracted.
func retractedAdvancesTuple(issueKey, priority string, at time.Time) []any {
	tuple := seededAdvancesTuple(issueKey, priority, at)
	tuple[slices.Index(seededTupleColumns, "asserted")] = false
	return tuple
}

// seededIssueKey is the key an issue of a bulk corpus carries: the project's key and its number,
// which is the spelling every route writes and every read addresses.
func seededIssueKey(project string, number int) string {
	return fmt.Sprintf("%s-%d", project, number)
}

// seededRank is the board key a bulk-written issue takes. The listing orders by status, then by
// this key, then by creation and the issue's own key, so zero-padded decimals put a corpus in
// the order its indexes run and a page of it is the rows the seed meant to be on it.
func seededRank(index int) string {
	return fmt.Sprintf("%08d", index)
}

// seedCursorFills runs the boot fills on newly seeded rows and verifies each recorded its
// completion. No pre-migration writer can have touched these rows, so there is no need to wait
// for transactions older than migration_xid, which may be working in another database.
func seedCursorFills(ctx context.Context, database *store.Store, passes ...*store.CursorFill) error {
	for _, pass := range passes {
		if _, err := database.Pool.Exec(ctx, `update `+pass.Table()+` set migration_xid = '0'::xid8`); err != nil {
			return fmt.Errorf("set %s's migration_xid below every transaction: %w", pass.Table(), err)
		}
		if _, err := pass.Run(ctx, database); err != nil {
			return fmt.Errorf("run the %s fill: %w", pass.Name(), err)
		}
		finished, err := pass.Done(ctx, database)
		if err != nil {
			return fmt.Errorf("read %s's fill completion: %w", pass.Table(), err)
		}
		if !finished {
			return fmt.Errorf("after the fill, %s reads done = false, want done", pass.Table())
		}
	}
	return nil
}

// openEmptyCorpusDatabase prepares the dedicated database a corpus command will seed.
func openEmptyCorpusDatabase(ctx context.Context, databaseURL string) (*store.Store, error) {
	if databaseURL == "" {
		return nil, fmt.Errorf("--database-url must name an existing empty database to migrate and seed")
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open the corpus database: %w", err)
	}
	if err := database.Migrate(ctx); err != nil {
		database.Pool.Close()
		return nil, fmt.Errorf("migrate the corpus database: %w", err)
	}
	var held bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from projects)`).Scan(&held); err != nil {
		database.Pool.Close()
		return nil, fmt.Errorf("read the corpus database's projects: %w", err)
	}
	if held {
		database.Pool.Close()
		return nil, fmt.Errorf("the database named by --database-url already holds a project; create an empty one with createdb and drop it after the run")
	}
	return database, nil
}
