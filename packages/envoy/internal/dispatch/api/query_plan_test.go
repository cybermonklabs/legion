package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

var requestSettings = []string{everyProjectSettings, "set local role " + store.RequestRole}

func planAsRequest(t testing.TB, database *store.Store, statement string, arguments ...any) json.RawMessage {
	t.Helper()
	return explaintest.AnalyzedPlanUnder(t, context.Background(), database.Pool, statement,
		append(slices.Clone(requestSettings), "set local enable_seqscan = off"), arguments...)
}

func calledEventKeys(t testing.TB, plan json.RawMessage) []string {
	t.Helper()
	var called []string
	for _, node := range explaintest.Nodes(t, plan) {
		if strings.HasSuffix(node.FunctionName, "_event_keys") {
			called = append(called, node.FunctionName)
		}
	}
	slices.Sort(called)
	return slices.Compact(called)
}

func requireEventsByKeys(t testing.TB, plan json.RawMessage, subject string, keys ...string) {
	t.Helper()
	if called := calledEventKeys(t, plan); !slices.Equal(called, keys) {
		t.Errorf("%s finds its events by %v, want %v:\n%s", subject, called, keys, plan)
	}
	reads := 0
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Relation != "events" || read.Node.Type == "Bitmap Heap Scan" {
			continue
		}
		reads++
		if read.Node.Index != "events_pkey" || !explaintest.CondNamesFirstKey(read.Node.IndexCond, "id") {
			t.Errorf("%s reads events by %s on `%s`, want the ids that a function gives:\n%s", subject, read.Node, read.Node.IndexCond, plan)
		}
	}
	if reads == 0 {
		t.Errorf("%s reads no events:\n%s", subject, plan)
	}
	for _, node := range explaintest.Nodes(t, plan) {
		if strings.HasSuffix(node.FunctionName, "_event_keys") && node.Loops > 1 {
			t.Errorf("%s calls %s %.0f times, want at most once:\n%s", subject, node.FunctionName, node.Loops, plan)
		}
	}
}

// Ask reads and transitions must seek events by payload ID. Otherwise their cost
// grows with the global event history.
// If this test fails because it is brittle, delete it.
func TestAskEventQueriesAvoidSequentialEventsScan(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	t.Run("check opened event before owner lock", func(t *testing.T) {
		plan := planAsRequest(t, database, askOwnerForTransitionQuery, "10000000-0000-0000-0000-000000000001")
		requireEventsByKeys(t, plan, "load the ask owner before locking it", "dispatch_ask_event_keys")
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

func projectDocumentsRig(t *testing.T) *crossRankRig {
	t.Helper()
	r := newCrossRankRig(t, nil)
	issue := createInteractionIssue(t, r.h, "CORE", "Documents of its own", "# Spec\n\nThe project's own documents.\n")
	createTestProject(t, r.h, "MISC")
	for _, name := range []string{"notes.md", "design.md", "plan.md"} {
		createProjectDocument(t, r.h, "CORE", name, "# "+name+"\n\nIts text.\n")
	}
	deleted := createProjectDocument(t, r.h, "CORE", "old.md", "# Old\n\nDeleted.\n")
	seedExec(t, r.db, "the project's deleted document", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1, now(), '{"kind":"user","id":"alice"}', 1)
		on conflict (artifact_id) do update set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by`, deleted.ID)
	createIssueDocument(t, r.h, issue.Key, "notes.md", "# Notes\n\nThe issue's own.\n")
	createProjectDocument(t, r.h, "MISC", "notes.md", "# Notes\n\nAnother project's.\n")
	seedExec(t, r.db, "the conversations' files", `
		insert into artifacts (session_id, slug, name, kind, created_by) values
			('01a1058e-f14f', 'notes-md', 'notes.md', 'file', '{"kind":"user","id":"alice"}'),
			('7c2d90b1-a3e5', 'design-md', 'design.md', 'file', '{"kind":"user","id":"alice"}')`)
	return r
}

// The reads of a project's own documents name `session_id is null` because the planner reads a
// partial index only where the statement's own conditions prove its predicate. The condition leaves
// out no row, since artifacts_one_owner holds every artifact with a project to a null session.
func TestTheProjectDocumentLookupReadsItsIndexAndAnswersAsWithoutItsSessionCondition(t *testing.T) {
	t.Parallel()
	r := projectDocumentsRig(t)
	ctx := context.Background()
	const target = "/api/v2/projects/CORE/artifacts?issue=none&include_deleted=true&limit=20"
	if response := <-r.send(ctx, target, http.MethodGet, target, nil); response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	keys := explaintest.NewIndexKeys(r.db.Pool)
	connection, err := r.db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	for _, read := range []struct {
		name      string
		statement crossRankStatement
		rows      int
	}{
		{"the lookup by file name", crossRankStatement{SQL: projectDocumentReferencesSQL, Args: []any{"CORE"}}, 4},
		{"the list's total", projectListStatement(t, r, target, "select count(*) from artifacts"), 1},
		{"the list's page", projectListStatement(t, r, target, "limit $2 offset $3"), 4},
	} {
		t.Run(read.name, func(t *testing.T) {
			const index = "artifacts_project_documents"
			statement, arguments := read.statement.SQL, read.statement.Args
			keys.RequireIndexKeyed(t, planWithoutSeqScans(t, r.db, statement, arguments...), index, read.name, explaintest.CondRequired)
			literals := make([]string, len(arguments))
			for position, argument := range arguments {
				literals[position] = fmt.Sprintf("'%v'", argument)
			}
			keys.RequireIndexKeyed(t, explaintest.GenericPlan(t, ctx, connection, "project_documents", statement,
				[]string{"text", "bigint", "bigint"}[:len(arguments)], literals, "set local enable_seqscan = off"),
				index, read.name+" under the generic plan", explaintest.CondRequired)

			without := strings.Replace(statement, " and session_id is null", "", 1)
			if without == statement {
				t.Fatalf("%s names no `and session_id is null`:\n%s", read.name, statement)
			}
			unproved := planWithoutSeqScans(t, r.db, without, arguments...)
			explaintest.RequireControlFails(t, read.name, "without its session condition", "a read of the index from one that cannot read it", unproved,
				func(tb testing.TB) { keys.RequireIndexKeyed(tb, unproved, index, read.name, explaintest.CondRequired) })
			answered, before := statementRows(t, r.db, statement, arguments...), statementRows(t, r.db, without, arguments...)
			if len(before) != read.rows || !slices.Equal(answered, before) {
				t.Errorf("%s answers\n%s\nwhere without its session condition it answers\n%s\nwant the same %d rows from both",
					read.name, strings.Join(answered, "\n"), strings.Join(before, "\n"), read.rows)
			}
		})
	}
}

func projectListStatement(t *testing.T, r *crossRankRig, request, marker string) crossRankStatement {
	t.Helper()
	for _, statement := range r.trace.of(request) {
		if strings.Contains(statement.SQL, marker) {
			return statement
		}
	}
	t.Fatalf("GET %s sent no statement that holds %q: %v", request, marker, r.trace.of(request))
	return crossRankStatement{}
}

func statementRows(t *testing.T, database *store.Store, statement string, arguments ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, arguments...)
	if err != nil {
		t.Fatalf("run the statement: %v", err)
	}
	answered, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		values, err := row.Values()
		return fmt.Sprint(values), err
	})
	if err != nil {
		t.Fatalf("read the statement's rows: %v", err)
	}
	return answered
}
