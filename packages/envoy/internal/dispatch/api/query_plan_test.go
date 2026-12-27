package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func planWithoutSeqScans(t *testing.T, database *store.Store, statement string, arguments ...any) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatalf("disable sequential scans: %v", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the statement: %v", err)
	}
	return explaintest.OnePlan(t, raw)
}

// Ask reads and transitions must seek events by payload ID. Otherwise their cost
// grows with the global event history.
// If this test fails because it is brittle, delete it.
func TestAskEventQueriesAvoidSequentialEventsScan(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	t.Run("check opened event before owner lock", func(t *testing.T) {
		plan := planWithoutSeqScans(t, database, askOwnerForTransitionQuery, "10000000-0000-0000-0000-000000000001")
		explaintest.NewIndexKeys(database.Pool).RequireIndexKeyed(t, plan,
			askPayloadIndex, "load the ask owner before locking it", explaintest.CondRequired)
	})
}

// Owner comment lists and recursive reply traversal are hot interactive paths.
// They must seek their owner or parent instead of scanning unrelated comments.
// If this test fails because it is brittle, delete it.
func TestCommentQueriesAvoidSequentialCommentsScan(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin explain transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatalf("disable sequential scans: %v", err)
	}

	for _, query := range []struct {
		name string
		sql  string
		args []any
	}{
		{
			name: "select comment thread page",
			sql:  commentThreadPageQuery,
			args: append((threadPage{limit: 20}).args("TEST-1"), "", "in"),
		},
		{
			name: "load comment reply chain",
			sql:  fmt.Sprintf(replyChainQuery, "reply_to"),
			args: []any{"10000000-0000-0000-0000-000000000001"},
		},
		{
			name: "load focused comment reply chain",
			sql:  focusedReplyChainQuery,
			args: []any{"10000000-0000-0000-0000-000000000001"},
		},
		{
			name: "load inbox ask reply chains",
			sql:  inboxsql.AskReplyChains,
			args: []any{[]string{"20000000-0000-0000-0000-000000000002"}},
		},
	} {
		t.Run(query.name, func(t *testing.T) {
			assertPlanAvoidsSequentialRelation(t, ctx, tx, query.sql, "comments", query.args...)
		})
	}
}

func assertPlanAvoidsSequentialRelation(t *testing.T, ctx context.Context, tx queryer, query, relation string, args ...any) {
	t.Helper()
	var planJSON []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+query, args...).Scan(&planJSON); err != nil {
		t.Fatalf("explain query: %v", err)
	}
	var plans []struct {
		Plan json.RawMessage `json:"Plan"`
	}
	if err := json.Unmarshal(planJSON, &plans); err != nil {
		t.Fatalf("decode explain output: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("explain plans = %#v, want one plan", plans)
	}
	if explaintest.SeqScansRelation(t, plans[0].Plan, relation) {
		t.Fatalf("query plan sequentially scans %s; want an index scan:\n%s", relation, planJSON)
	}
}

func projectDocumentLookupFixture(t *testing.T) *store.Store {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "CORE", "Documents of its own", "# Spec\n\nThe project's own documents.\n")
	createTestProject(t, handler, "MISC")
	for _, name := range []string{"notes.md", "design.md", "plan.md"} {
		createProjectDocument(t, handler, "CORE", name, "# "+name+"\n\nIts text.\n")
	}
	deleted := createProjectDocument(t, handler, "CORE", "old.md", "# Old\n\nDeleted.\n")
	seedExec(t, database, "the project's deleted document", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1, now(), '{"kind":"user","id":"alice"}', 1)
		on conflict (artifact_id) do update set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by`, deleted.ID)
	createIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nThe issue's own.\n")
	createProjectDocument(t, handler, "MISC", "notes.md", "# Notes\n\nAnother project's.\n")
	seedExec(t, database, "the conversations' files", `
		insert into artifacts (session_id, slug, name, kind, created_by) values
			('01a1058e-f14f', 'notes-md', 'notes.md', 'file', '{"kind":"user","id":"alice"}'),
			('7c2d90b1-a3e5', 'design-md', 'design.md', 'file', '{"kind":"user","id":"alice"}')`)
	return database
}

// The lookup of a project's own documents names `session_id is null` because the planner reads a
// partial index only where the statement's own conditions prove its predicate. The condition leaves
// out no row, since artifacts_one_owner holds every artifact with a project to a null session.
func TestTheProjectDocumentLookupReadsItsIndexAndAnswersAsWithoutItsSessionCondition(t *testing.T) {
	t.Parallel()
	database := projectDocumentLookupFixture(t)
	ctx := context.Background()
	keys := explaintest.NewIndexKeys(database.Pool)
	const index, subject = "artifacts_project_documents", "the lookup of a project's documents"
	keys.RequireIndexKeyed(t, planWithoutSeqScans(t, database, projectDocumentReferencesSQL, "CORE"), index, subject, explaintest.CondRequired)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plan: %v", err)
	}
	defer connection.Release()
	keys.RequireIndexKeyed(t, explaintest.GenericPlan(t, ctx, connection, "project_document_references", projectDocumentReferencesSQL,
		[]string{"text"}, []string{"'CORE'"}, "set local enable_seqscan = off"), index, subject+" under the generic plan", explaintest.CondRequired)

	without := strings.Replace(projectDocumentReferencesSQL, " and session_id is null", "", 1)
	if without == projectDocumentReferencesSQL {
		t.Fatalf("the lookup names no `and session_id is null`:\n%s", projectDocumentReferencesSQL)
	}
	unproved := planWithoutSeqScans(t, database, without, "CORE")
	explaintest.RequireControlFails(t, subject, "without its session condition", "a lookup that reads the index from one that cannot", unproved,
		func(tb testing.TB) { keys.RequireIndexKeyed(tb, unproved, index, subject, explaintest.CondRequired) })
	answered, before := projectDocumentLookupRows(t, database, projectDocumentReferencesSQL), projectDocumentLookupRows(t, database, without)
	if len(before) != 4 || !slices.Equal(answered, before) {
		t.Errorf("the lookup answers\n%s\nwhere without its session condition it answers\n%s\nwant the project's 4 own documents from both, the deleted one among them",
			strings.Join(answered, "\n"), strings.Join(before, "\n"))
	}
}

func projectDocumentLookupRows(t *testing.T, database *store.Store, statement string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, "CORE")
	if err != nil {
		t.Fatalf("look up the project's documents: %v", err)
	}
	answered, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		values, err := row.Values()
		return fmt.Sprint(values), err
	})
	if err != nil {
		t.Fatalf("read the project's documents: %v", err)
	}
	return answered
}
