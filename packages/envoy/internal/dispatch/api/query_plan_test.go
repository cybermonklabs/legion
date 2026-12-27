package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// Nested loops are off, so a walk whose depths the planner may join as it chooses reads its table
// by a hash or a merge instead, and only a lookup held to its parent's row still reads that table
// keyed by the walked row.
func TestRecursiveThreadWalksSeekEachParent(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	session := "s1"
	for _, walk := range []struct {
		name, statement, relation, keyed string
		args                             []any
	}{
		{
			name:      "comment reply chain",
			statement: fmt.Sprintf(replyChainQuery, "reply_to"),
			relation:  "comments",
			keyed:     "reply_to = r.id",
			args:      []any{"10000000-0000-0000-0000-000000000001"},
		},
		{
			name:      "message reply chains",
			statement: messageReplyChainsQuery,
			relation:  "messages",
			keyed:     "in_reply_to = r.id",
			args:      []any{[]string{"10000000-0000-0000-0000-000000000001"}},
		},
		{
			name:      "scoped message reply chains",
			statement: scopedMessageReplyChainsQuery,
			relation:  "messages",
			keyed:     "in_reply_to = r.id",
			args: []any{
				[]string{"10000000-0000-0000-0000-000000000001"},
				refs.VisibilityArg(model.Actor{ID: "alice", Kind: "user"}),
			},
		},
		{
			name:      "inbox ask reply chains",
			statement: inboxsql.AskReplyChains,
			relation:  "comments",
			keyed:     "reply_to = r.id",
			args:      []any{[]string{"20000000-0000-0000-0000-000000000002"}},
		},
		{
			name:      "every session's unread direct replies",
			statement: "with recursive" + unreadDirectRepliesCTE + " select count(*) from unread_direct_replies",
			relation:  "messages",
			keyed:     "in_reply_to = direct_thread",
			args:      unreadDirectRepliesArgs("alice", nil),
		},
		{
			name:      "one conversation's unread direct replies",
			statement: "with recursive" + unreadDirectRepliesOfRootCTE + " select count(*) from unread_direct_replies",
			relation:  "messages",
			keyed:     "in_reply_to = direct_thread",
			args:      append(unreadDirectRepliesArgs("alice", &session), "10000000-0000-0000-0000-000000000001"),
		},
	} {
		t.Run(walk.name, func(t *testing.T) {
			ctx := context.Background()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the plan's transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, "set local enable_seqscan = off; set local enable_nestloop = off"); err != nil {
				t.Fatalf("disable sequential scans and nested loops: %v", err)
			}
			var raw []byte
			if err := tx.QueryRow(ctx, "explain (format json) "+walk.statement, walk.args...).Scan(&raw); err != nil {
				t.Fatalf("explain the walk: %v", err)
			}
			plan := explaintest.OnePlan(t, raw)
			if !slices.ContainsFunc(explaintest.IndexScans(t, plan), func(scan explaintest.IndexScan) bool {
				return scan.Relation == walk.relation && strings.Contains(scan.Cond, walk.keyed)
			}) {
				t.Fatalf("no index read of %s is keyed by the walked row (%s):\n%s", walk.relation, walk.keyed, plan)
			}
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
