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
