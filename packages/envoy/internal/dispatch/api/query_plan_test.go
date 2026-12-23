package api

import (
	"context"
	"encoding/json"
	"fmt"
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

// TestTheInboxReplyChainsProbeTheRepliesOfEachHeldComment holds inboxAskReplyChainsQuery's
// recursive step to a probe of comments_reply_to keyed on the comment the walk holds, whichever
// join the planner prefers. Its plan is read with nested loops off, as well as sequential scans,
// which leaves the planner every join that reads the whole index, as production's chose. The
// control is the step as a join, as it stood before: there it reads comments_reply_to under no
// index condition.
func TestTheInboxReplyChainsProbeTheRepliesOfEachHeldComment(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	keys := explaintest.NewIndexKeys(database.Pool)
	asks := []string{"20000000-0000-0000-0000-000000000002"}
	plan := func(statement string) json.RawMessage {
		return explaintest.AnalyzedPlanUnder(t, context.Background(), database.Pool, statement,
			[]string{"set local enable_seqscan = off", "set local enable_nestloop = off"}, asks)
	}
	check := func(plan json.RawMessage) func(testing.TB) {
		return func(t testing.TB) {
			if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, "comments"); len(unkeyed) != 0 {
				t.Errorf("the Inbox's reply chains read comments by %v, under no index condition:\n%s", unkeyed, plan)
			}
			keys.RequireIndexKeyed(t, plan, "comments_reply_to", "the walk's recursive step", explaintest.CondRequired)
		}
	}
	check(plan(inboxsql.AskReplyChains))(t)
	control := explaintest.Spliced(t, inboxsql.AskReplyChains, explaintest.Part{
		Name:   "the recursive step as a join",
		Opens:  "select r.thread_id, reply.*",
		Closes: "\n\t\t)\n",
		Text:   "select r.thread_id, " + inboxsql.CommentThreadColumns + "\n\t\t\tfrom comments c join replies r on c.reply_to = r.id",
	})
	controlPlan := plan(control)
	explaintest.RequireControlFails(t, "the step as a join", "the control",
		"a probe of each held comment's replies from a read of every replying comment", controlPlan, check(controlPlan))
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
