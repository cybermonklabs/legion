package api

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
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

// An ask's reads and transitions of its own events by the payload id - each listed ask's opening
// event (events.OpenedEventIDs, which every read of an ask makes), the check of a transition that
// its ask has an opening event before the owner lock (askOwnerForTransitionQuery, through
// events.AskOpenedEventExistsSQL), its edit history (askEditsStatement), its answers
// (askAnswersStatement) and its rewrite (askRewritesStatement, and askEditsAndRewriteStatement of
// the single-ask read) - must seek events by payload id: otherwise their cost grows with the
// global event history. Under row security that index is read by an owner lookup given the asks'
// ids (plan D6, form F2: dispatch_ask_opened_event_ids, dispatch_ask_edit_events,
// dispatch_ask_answered_events), so each statement is explained as the request role runs it
// (requestPlanWithoutSeqScans), where it reads the asks under the viewer and calls its lookup,
// and the lookup's body as its owner runs it (candidatePlanWithoutSeqScans), where it reads the
// events of those asks; neither plan may scan events. The opening events' statement is the one
// events.QueueOpenedEventIDs queues, and its row and the transition's row hold both plans to the
// ask's id as the Index Cond of each read of events_ask_payload_id (keyed), and the body to such a
// read: under row security the payload's ->> keeps no index condition, so the request role reads
// that index whole, the id a Filter on each entry, which no sequential scan shows.
func TestAskEventQueriesAvoidSequentialEventsScan(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	const ask = "00000000-0000-4000-8000-000000000001"
	opened := &pgx.Batch{}
	events.QueueOpenedEventIDs(context.Background(), opened, []string{ask}, map[string]int64{})
	if len(opened.QueuedQueries) != 1 {
		t.Fatalf("events.QueueOpenedEventIDs queued %d statements for one ask, want one", len(opened.QueuedQueries))
	}
	keys := explaintest.NewIndexKeys(database.Pool)
	for _, query := range []struct {
		name, sql, lookup string
		args, lookupArgs  []any
		// keyed, where set, is the index that each plan reads only by an Index Cond on its first
		// key column, the ask's id, and that the lookup's body reads.
		keyed string
	}{
		{name: "attach opened event ids", sql: opened.QueuedQueries[0].SQL, args: opened.QueuedQueries[0].Arguments,
			lookup: "dispatch_ask_opened_event_ids", lookupArgs: []any{[]string{ask}}, keyed: "events_ask_payload_id"},
		{name: "check opened event before owner lock", sql: askOwnerForTransitionQuery, args: []any{ask},
			lookup: "dispatch_ask_opened_event_ids", lookupArgs: []any{[]string{ask}}, keyed: askPayloadIndex},
		{name: "load ask edits", sql: askEditsStatement, args: []any{[]string{ask}},
			lookup: "dispatch_ask_edit_events", lookupArgs: []any{ask}},
		{name: "load ask answers", sql: askAnswersStatement, args: []any{[]string{ask}},
			lookup: "dispatch_ask_answered_events", lookupArgs: []any{[]string{ask}}},
		{name: "load ask rewrites", sql: askRewritesStatement, args: []any{[]string{ask}, intervalOf(askRewriteBound())},
			lookup: "dispatch_ask_edit_events", lookupArgs: []any{ask}},
		{name: "load ask edits and rewrite", sql: askEditsAndRewriteStatement, args: []any{ask, intervalOf(askRewriteBound())},
			lookup: "dispatch_ask_edit_events", lookupArgs: []any{ask}},
	} {
		t.Run(query.name, func(t *testing.T) {
			plan := requestPlanWithoutSeqScans(t, database, query.sql, query.args...)
			if query.keyed != "" {
				requireReadsKeyed(t, keys, plan, query.keyed, "the statement's plan under the request role")
			}
			if explaintest.SeqScansRelation(t, plan, "events") {
				t.Fatalf("the statement's plan under the request role sequentially scans events; want an index scan:\n%s", plan)
			}
			if !planCallsFunction(t, plan, query.lookup) {
				t.Fatalf("the statement's plan under the request role calls no %s:\n%s", query.lookup, plan)
			}
			body := candidatePlanWithoutSeqScans(t, database, query.lookup, query.lookupArgs...)
			if explaintest.SeqScansRelation(t, body, "events") {
				t.Fatalf("%s's body sequentially scans events; want an index scan:\n%s", query.lookup, body)
			}
			if query.keyed != "" {
				keys.RequireIndexKeyed(t, body, query.keyed, query.lookup+"'s body", explaintest.CondRequired)
			}
		})
	}
}

// requireReadsKeyed fails t where plan reads index under no Index Cond on that index's first key
// column: such a read walks the whole index and tests the column in a Filter on each entry.
// subject names the plan.
func requireReadsKeyed(t *testing.T, keys *explaintest.IndexKeys, plan json.RawMessage, index, subject string) {
	t.Helper()
	firstKey := keys.FirstKey(t, index)
	for _, scan := range explaintest.IndexScans(t, plan) {
		if scan.Index == index && !explaintest.CondNamesFirstKey(scan.Cond, firstKey) {
			t.Fatalf("%s reads %s by %s with no Index Cond on its first key column `%s` (Index Cond: %q), so a Filter tests that column on each entry of the index:\n%s",
				subject, index, scan, firstKey, scan.Cond, plan)
		}
	}
}

// Owner comment lists and recursive reply traversal are hot interactive paths.
// They must seek their owner or parent instead of scanning unrelated comments, as the request
// role reads them under row security (requestPlanWithoutSeqScans).
func TestCommentQueriesAvoidSequentialCommentsScan(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)

	for _, query := range []struct {
		name string
		sql  string
		args []any
	}{
		{
			name: "load issue owner comments",
			sql: `select ` + commentColumns + `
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
			sql:  inboxAskReplyChainsQuery,
			args: []any{[]string{"20000000-0000-0000-0000-000000000002"}},
		},
	} {
		t.Run(query.name, func(t *testing.T) {
			if plan := requestPlanWithoutSeqScans(t, database, query.sql, query.args...); explaintest.SeqScansRelation(t, plan, "comments") {
				t.Fatalf("query plan under the request role sequentially scans comments; want an index scan:\n%s", plan)
			}
		})
	}
}
