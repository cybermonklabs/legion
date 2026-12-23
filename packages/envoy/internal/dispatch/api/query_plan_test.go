package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// planWithoutSeqScans is the plan Postgres builds for statement with sequential scans off, in a
// transaction of its own. A test fixture holds a handful of rows, which is read fastest whole
// however the statement is written, so without that setting the planner answers a sequential
// scan whatever indexes exist and the plan says nothing about the statement. With it, a read
// that no index serves still shows up: as a scan carrying no index condition.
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
func TestAskEventQueriesAvoidSequentialEventsScan(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	t.Run("check opened event before owner lock", func(t *testing.T) {
		plan := planWithoutSeqScans(t, database, askOwnerForTransitionQuery, "10000000-0000-0000-0000-000000000001")
		explaintest.NewIndexKeys(database.Pool).RequireIndexKeyed(t, plan,
			askPayloadIndex, "load the ask owner before locking it", explaintest.CondRequired)
	})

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
			name: "attach opened event ids",
			sql: `select payload->>'id', min(id)
				from events
				where type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')
				  and payload->>'id' = any($1)
				group by payload->>'id'`,
			args: []any{[]string{"ask-id"}},
		},
		{
			name: "load ask edits",
			// loadAskEditsByAsk at the present.
			sql: `select e.payload->>'id', e.payload->'previous', e.payload->'edited_by', e.created_at
				from events e
				where e.type = 'ask.edited' and e.payload->>'id' = any($1::text[])
				order by e.payload->>'id', e.id`,
			args: []any{[]string{"ask-id"}},
		},
	} {
		t.Run(query.name, func(t *testing.T) {
			assertPlanAvoidsSequentialRelation(t, ctx, tx, query.sql, "events", query.args...)
		})
	}
}

// Owner comment lists and recursive reply traversal are hot interactive paths.
// They must seek their owner or parent instead of scanning unrelated comments.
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
			name: "load issue owner comments",
			sql: `select ` + inboxsql.CommentColumns + `
				from comments
				where issue_key = $1 and ($2 = '' or anchor->>'artifact_id' = $2)
				order by created_at, id`,
			args: []any{"TEST-1", ""},
		},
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

// projectDocumentLookupFixture is a database whose artifacts hold project CORE's own documents,
// among them one its delete marked, beside its issue's spec and documents, another project's
// document and conversations' files and an image, which carry a session and no project: each row
// the lookup of CORE's own documents (projectDocumentReferencesSQL) reads or leaves out. The mark
// is written as artifact_deletions holds one, since no route removes a project's document.
func projectDocumentLookupFixture(t *testing.T) *store.Store {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "CORE", "Documents of its own", "# Spec\n\nThe project's own documents.\n")
	createTestProject(t, handler, "MISC")
	for _, name := range []string{"notes.md", "design.md", "plan.md"} {
		createProjectDocument(t, handler, "CORE", name, "# "+name+"\n\nIts text.\n")
	}
	deleted := createProjectDocument(t, handler, "CORE", "old.md", "# Old\n\nDeleted.\n")
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1, now(), '{"kind":"user","id":"alice"}', 1)
		on conflict (artifact_id) do update
			set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by, delete_count = artifact_deletions.delete_count + 1
	`, deleted.ID); err != nil {
		t.Fatalf("mark old.md deleted: %v", err)
	}
	createIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nThe issue's own.\n")
	createProjectDocument(t, handler, "MISC", "notes.md", "# Notes\n\nAnother project's.\n")
	if _, err := database.Pool.Exec(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by) values
			('01a1058e-f14f', 'notes-md', 'notes.md', 'file', '{"kind":"user","id":"alice"}'),
			('01a1058e-f14f', 'shot-png', 'shot.png', 'image', '{"kind":"user","id":"alice"}'),
			('7c2d90b1-a3e5', 'design-md', 'design.md', 'file', '{"kind":"user","id":"alice"}')
	`); err != nil {
		t.Fatalf("store the conversations' files: %v", err)
	}
	return database
}

// The lookup of a project's own documents by file name (projectDocumentReferencesSQL), which every
// miss of a project document's slug sends, reads artifacts through artifacts_project_documents
// (0091), keyed on project_key, under the plan made for its value and the generic plan a cached
// statement settles on: the planner uses a partial index only where the statement's own terms
// prove its predicate, `issue_key is null and session_id is null`.
func TestTheProjectDocumentLookupReadsThroughTheProjectDocumentsIndex(t *testing.T) {
	t.Parallel()
	database := projectDocumentLookupFixture(t)
	ctx := context.Background()
	keys := explaintest.NewIndexKeys(database.Pool)
	keys.RequireIndexKeyed(t, planWithoutSeqScans(t, database, projectDocumentReferencesSQL, "CORE"),
		"artifacts_project_documents", "the lookup of a project's documents, planned for its value", explaintest.CondRequired)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plan: %v", err)
	}
	defer connection.Release()
	generic := explaintest.GenericPlan(t, ctx, connection, "project_document_references", projectDocumentReferencesSQL,
		[]string{"text"}, []string{"'CORE'"}, "set local enable_seqscan = off")
	if explaintest.SeqScansRelation(t, generic, "artifacts") {
		t.Errorf("the lookup of a project's documents, under the generic plan, reads artifacts sequentially:\n%s", explaintest.Outline(t, generic))
	}
	keys.RequireIndexKeyed(t, generic, "artifacts_project_documents", "the lookup of a project's documents, under the generic plan", explaintest.CondRequired)
}

// The lookup of a project's own documents (projectDocumentReferencesSQL) names
// `session_id is null` so that its planner can read artifacts_project_documents, and the term
// leaves out no row: artifacts_one_owner holds every artifact with a project to a null session. On
// a table holding the project's own documents beside its issue's, another project's and
// conversations' files, the lookup answers the rows the statement without the term answers, every
// column alike and in the same order.
func TestTheProjectDocumentLookupAnswersWhatItAnswersWithoutItsSessionTerm(t *testing.T) {
	t.Parallel()
	database := projectDocumentLookupFixture(t)
	without := strings.Replace(projectDocumentReferencesSQL, " and session_id is null", "", 1)
	if without == projectDocumentReferencesSQL {
		t.Fatalf("the lookup names no `and session_id is null`:\n%s", projectDocumentReferencesSQL)
	}
	answered, before := projectLookupRows(t, database, projectDocumentReferencesSQL), projectLookupRows(t, database, without)
	if len(before) < 3 {
		t.Fatalf("the lookup without the term answers %d rows, want the project's own documents:\n%s", len(before), strings.Join(before, "\n"))
	}
	if !slices.Equal(answered, before) {
		t.Errorf("the lookup answers\n%s\nwhere without the term it answers\n%s", strings.Join(answered, "\n"), strings.Join(before, "\n"))
	}
}

// projectLookupRows is each row statement, a lookup of a project's documents, answers for project
// CORE, in order, its columns' values written out.
func projectLookupRows(t *testing.T, database *store.Store, statement string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, "CORE")
	if err != nil {
		t.Fatalf("look up the project's documents: %v", err)
	}
	defer rows.Close()
	var answered []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a document of the project: %v", err)
		}
		answered = append(answered, fmt.Sprint(values))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the project's documents: %v", err)
	}
	return answered
}
