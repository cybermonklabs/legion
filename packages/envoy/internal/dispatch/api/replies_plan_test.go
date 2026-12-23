package api

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The Inbox's thread read and its count run on every page view and every badge refresh, so each
// must read only the caller's own rows through the index its state has, never a scan of
// user_threads, which holds a row for every thread anyone ever wrote in, and never a sort of what
// it reads, since the index already answers in the state's own order: user_threads_unread_covering
// for state=unread, user_threads_inbox for state=inbox, and user_threads_dismissed_covering for
// state=dismissed. The last also serves the Dismissed cursor.
//
// The Agent half of each state is here too. Its rows come from the posts themselves, read one
// root at a time (api/replies_agent.go), and the dismissal it tests is a row of
// user_agent_comment_thread_dismissed (20261223091011): the Inbox's own reads take the person's
// marks as one set, which the login index answers, and the Dismissed view reads those marks in the
// order it answers in, which is the same index's other half. Neither may scan that table, and
// neither may sort it: the sorts those plans do carry are the list's own - the order the Inbox's
// two states answer in, over the roots they found - so what each Agent case holds is that no sort
// stands in for the dismissal, named by its column.
//
// The last case is no read at all but the write that clears a mark, which is here because it is
// the one reader of that table's key: every session reply runs it, and its column order is the
// only thing keeping it off a scan.
//
// Bitmap scans are off with sequential scans: on a fixture this small a bitmap scan of either index
// is the cheapest plan, and a bitmap scan answers in heap order, which loses exactly the order
// these reads are pinned to.
func TestMyRepliesQueriesReadTheirStatesIndex(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin explain transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range []string{"set local enable_seqscan = off", "set local enable_bitmapscan = off"} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	// An unpaged read: the limit is null, which is what an Inbox read sends. A Dismissed page is
	// 200 rows from a cursor.
	var everyRow *int
	oneIssuesPage := 200
	dismissedPage := myRepliesDismissedPage
	cursorAt := "2026-11-05T09:00:00Z"
	cursorThread := "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	viewer := access.VisibilityArgument(model.Viewer{Open: true, Sees: []string{"TEST"}})
	replyArgs := func(extra ...any) []any {
		return append([]any{"alice", "", nil, viewer}, extra...)
	}
	agentArgs := func(extra ...any) []any {
		return append([]any{"alice", "alice", nil}, extra...)
	}
	for _, query := range []struct {
		name  string
		sql   string
		args  []any
		index string
		// relation is the table the read may not scan sequentially, and noSortOn the column no
		// Sort node's key may name. An empty noSortOn holds the plan to no Sort node at all.
		relation string
		noSortOn string
	}{
		{"the unread count", myRepliesCountQuery, replyArgs(), "user_threads_unread_covering", "user_threads", ""},
		{"every unread row", myRepliesPageQuery, replyArgs(everyRow), "user_threads_unread_covering", "user_threads", ""},
		{"one issue's unread set", myRepliesPageQuery, []any{"alice", "TEST-1", nil, viewer, &oneIssuesPage}, "user_threads_unread_covering", "user_threads", ""},
		{"the inbox count", myRepliesInboxCountQuery, replyArgs(), "user_threads_inbox", "user_threads", ""},
		{"every row under state=inbox", myRepliesInboxPageQuery, replyArgs(everyRow), "user_threads_inbox", "user_threads", ""},
		// The Dismissed view has no count: its total is the page it answers on /api/v1
		// (listMyReplies) and null on /api/v2 (listMyThreadsV2).
		{"the first page under state=dismissed", myRepliesDismissedPageQuery, replyArgs(&dismissedPage), "user_threads_dismissed_covering", "user_threads", ""},
		{
			"a page under state=dismissed from its cursor", myRepliesDismissedFromQuery,
			replyArgs(&dismissedPage, cursorAt, cursorThread), "user_threads_dismissed_covering", "user_threads", "",
		},
		// The Inbox's own states read the person's dismissal marks as one set rather than asking
		// the table about one root at a time, so what answers them is the login index, not the
		// primary key. The key is what a dismiss and a restore write by, and what the trigger of
		// 20261223091012 deletes through: its comment_id leads for that delete's sake, which is
		// the case below.
		{
			"the agent rows under state=inbox", myAgentInboxRowsQuery, agentArgs(everyRow),
			"user_agent_comment_thread_dismissed_login_dismissed_at", "user_agent_comment_thread_dismissed", "dismissed_at",
		},
		{
			"the agent rows and total under state=inbox", myAgentCountedInboxRowsQuery, agentArgs(everyRow),
			"user_agent_comment_thread_dismissed_login_dismissed_at", "user_agent_comment_thread_dismissed", "dismissed_at",
		},
		{
			"the agent rows under state=dismissed", myAgentDismissedRowsQuery, agentArgs(&dismissedPage),
			"user_agent_comment_thread_dismissed_login_dismissed_at", "user_agent_comment_thread_dismissed", "dismissed_at",
		},
		{
			"an agent page under state=dismissed from its cursor", myAgentDismissedFromQuery,
			agentArgs(&dismissedPage, cursorAt, cursorThread),
			"user_agent_comment_thread_dismissed_login_dismissed_at", "user_agent_comment_thread_dismissed", "dismissed_at",
		},
		// The trigger of 20261223091012 runs in the transaction of every session reply in a direct
		// conversation and deletes by the root alone - the reply does not name whoever dismissed
		// the thread - so the key's leading column is the whole reason it is (comment_id, login):
		// under the other order this delete scans a table holding a row per person per thread they
		// have ever dismissed. The statement is the trigger's own (20261223091012's up-file), which
		// names the root and nothing else, with the casts this file's other reads bind their text
		// through.
		{
			"the clear trigger's delete",
			`delete from user_agent_comment_thread_dismissed
				where comment_id = $1::text::uuid`,
			[]any{cursorThread},
			"user_agent_comment_thread_dismissed_pkey", "user_agent_comment_thread_dismissed", "",
		},
	} {
		t.Run(query.name, func(t *testing.T) {
			var planJSON []byte
			if err := tx.QueryRow(ctx, "explain (format json) "+query.sql, query.args...).Scan(&planJSON); err != nil {
				t.Fatalf("explain: %v", err)
			}
			plan := explaintest.OnePlan(t, planJSON)
			if explaintest.SeqScansRelation(t, plan, query.relation) {
				t.Fatalf("plan scans %s:\n%s", query.relation, planJSON)
			}
			if !planReadsIndex(t, plan, query.index) {
				t.Fatalf("plan does not read %s:\n%s", query.index, planJSON)
			}
			for _, key := range planSortKeys(t, plan) {
				if query.noSortOn == "" {
					t.Fatalf("plan sorts on %s, which its index already answers in:\n%s", key, planJSON)
				}
				if strings.Contains(key, query.noSortOn) {
					t.Fatalf("plan sorts on %s, which %s already answers in:\n%s", key, query.index, planJSON)
				}
			}
		})
	}
	t.Run("the generic unread count reads only the index", func(t *testing.T) {
		results, err := tx.Conn().PgConn().Exec(ctx, "explain (generic_plan, format json) "+myRepliesCountQuery).ReadAll()
		if err != nil || len(results) != 1 || len(results[0].Rows) != 1 {
			t.Fatalf("explain the generic unread count: %d results, error %v", len(results), err)
		}
		planJSON := results[0].Rows[0][0]
		found := false
		for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, planJSON)) {
			if node.Relation != "user_threads" {
				continue
			}
			if node.Type != "Index Only Scan" || node.Index != "user_threads_unread_covering" {
				t.Fatalf("generic unread count reads user_threads outside its covering index:\n%s", planJSON)
			}
			found = true
		}
		if !found {
			t.Fatalf("generic unread count did not read user_threads:\n%s", planJSON)
		}
	})

	t.Run("forward Dismissed pages and filtered restores", func(t *testing.T) {
		after := &myRepliesCursor{at: cursorAt, thread: cursorThread}
		credential, err := access.CredentialArgument(model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{Scopes: model.Scopes}})
		if err != nil {
			t.Fatal(err)
		}
		const replyIndex = "user_threads_dismissed_covering"
		const agentIndex = "user_agent_comment_thread_dismissed_login_dismissed_at"
		type read struct {
			name, sql, relation, cursorID string
			args                          []any
			indexes                       []string
		}
		reads := []read{
			{"Reply page after its cursor", myRepliesDismissedForwardQuery(nil), "user_threads", "thread_id",
				withAfter(replyArgs(&dismissedPage), after), []string{replyIndex}},
			{"Agent page after its cursor", myAgentDismissedForwardQuery(nil), "user_agent_comment_thread_dismissed", "comment_id",
				withAfter(agentArgs(&dismissedPage), after), []string{agentIndex}},
			{"filtered Reply restore", inboxRestoreReplyThreads, "user_threads", "",
				[]any{"alice", "", nil, cursorAt, nil, true, []string{"TEST"}, []string{"comment"}, credential},
				[]string{replyIndex, "user_threads_dismissed"}},
			{"filtered Agent restore", inboxRestoreAgentThreads, "user_agent_comment_thread_dismissed", "",
				agentArgs(cursorAt), []string{agentIndex}},
		}
		explain := func(t *testing.T, conn queryer, read read) json.RawMessage {
			t.Helper()
			var raw []byte
			if err := conn.QueryRow(ctx, "explain (format json) "+read.sql, read.args...).Scan(&raw); err != nil {
				t.Fatalf("explain %s: %v", read.name, err)
			}
			return explaintest.OnePlan(t, raw)
		}
		check := func(t testing.TB, read read, plan json.RawMessage) {
			t.Helper()
			if explaintest.SeqScansRelation(t, plan, read.relation) {
				t.Errorf("%s scans %s:\n%s", read.name, read.relation, plan)
			}
			for _, node := range explaintest.Nodes(t, plan) {
				if !slices.Contains(read.indexes, node.Index) || !strings.Contains(node.IndexCond, "login") {
					continue
				}
				if read.cursorID == "" ||
					strings.Contains(node.IndexCond, "dismissed_at") &&
						strings.Contains(node.IndexCond, read.cursorID) && strings.Contains(node.IndexCond, " > ") {
					return
				}
			}
			t.Errorf("%s does not seek through a dismissal index %v:\n%s", read.name, read.indexes, plan)
		}

		// A forward page must seek to its cursor rather than walk the index from the beginning.
		// A restore has no page, but must find the caller's dismissed rows through an index.
		withoutIndexes, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer withoutIndexes.Rollback(ctx)
		if _, err := withoutIndexes.Exec(ctx, `drop index user_threads_dismissed_covering, user_threads_dismissed,
			user_agent_comment_thread_dismissed_login_dismissed_at`); err != nil {
			t.Fatalf("drop the dismissal indexes for the plan control: %v", err)
		}
		for _, read := range reads {
			plan := explain(t, withoutIndexes, read)
			explaintest.RequireControlFails(t, read.name, "without dismissal indexes", "an indexed dismissal read from its fallback", plan,
				func(t testing.TB) { check(t, read, plan) })
		}
		if err := withoutIndexes.Rollback(ctx); err != nil {
			t.Fatalf("restore the dismissal indexes after the plan control: %v", err)
		}
		for _, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				check(t, read, explain(t, tx, read))
			})
		}
	})
}

// TestAPersonsDirectRootsAreReadThroughTheirIndex holds the two reads that start from one person's
// own direct conversations to comments_direct_roots (20261223091452): the Inbox's Agent rows
// (myAgentInboxRowsQuery, api/replies_agent.go) and the count of unread replies the Agents badge
// reads (userAgentStatesQuery, api/state.go, over unreadDirectRepliesCTE). The store holds 4,000
// conversations of 200 people with 50 sessions, each answered once, and is analysed, so each plan
// is the one the planner chooses for one person's read, with no plan switched off: without the
// index each read walks every post of every direct conversation, or the whole of comments.
func TestAPersonsDirectRootsAreReadThroughTheirIndex(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	for _, seed := range []string{
		`insert into comments (id, direct_session_id, author, body, created_at)
		 select gen_random_uuid(), 'session-' || (n % 50), jsonb_build_object('kind', 'user', 'id', 'Person-' || (n % 200)),
		        'A direct post.', now() - n * interval '1 minute'
		 from generate_series(1, 4000) n`,
		`insert into comments (id, direct_session_id, reply_to, author, body, created_at)
		 select gen_random_uuid(), root.direct_session_id, root.id,
		        jsonb_build_object('kind', 'session', 'id', root.direct_session_id), 'A reply.', root.created_at + interval '1 second'
		 from comments root where root.direct_session_id is not null and root.reply_to is null`,
		`analyze comments`,
	} {
		if _, err := database.Pool.Exec(ctx, seed); err != nil {
			t.Fatalf("seed the direct conversations: %v", err)
		}
	}
	person := unreadDirectRepliesArgs("Person-7", nil)
	for _, read := range []struct {
		name, sql string
		args      []any
	}{
		{"the Inbox's Agent rows", myAgentInboxRowsQuery, append(slices.Clone(person), nil)},
		{"the unread count of the Agents badge", userAgentStatesQuery, person},
	} {
		t.Run(read.name, func(t *testing.T) {
			var planJSON []byte
			if err := database.Pool.QueryRow(ctx, "explain (format json) "+read.sql, read.args...).Scan(&planJSON); err != nil {
				t.Fatalf("explain: %v", err)
			}
			if !planReadsIndex(t, explaintest.OnePlan(t, planJSON), "comments_direct_roots") {
				t.Fatalf("plan does not read comments_direct_roots:\n%s", planJSON)
			}
			t.Logf("the plan of %s:\n%s", read.name, planJSON)
		})
	}
}

// planSortKeys is the Sort Key of every Sort node of planJSON, at any depth, as the plan writes it.
// A read whose order its index already answers in carries none.
func planSortKeys(t *testing.T, planJSON json.RawMessage) []string {
	t.Helper()
	var node struct {
		NodeType string            `json:"Node Type"`
		SortKey  []string          `json:"Sort Key"`
		Plans    []json.RawMessage `json:"Plans"`
	}
	if err := json.Unmarshal(planJSON, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	keys := []string{}
	if node.NodeType == "Sort" {
		keys = append(keys, strings.Join(node.SortKey, ", "))
	}
	for _, child := range node.Plans {
		keys = append(keys, planSortKeys(t, child)...)
	}
	return keys
}
