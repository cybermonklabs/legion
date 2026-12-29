package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var asOfCorpusDerived = []string{
	"projects", "issues", "artifacts", "artifact_versions", "artifact_version_counts", "document_search", "events",
	"issue_sessions", "asks", "comments", "messages",
}

func deriveAsOfCorpus(t *testing.T, database *store.Store) (bool, map[string]int64) {
	t.Helper()
	var filled, copied bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from public.events), to_regclass('corpus.events') is not null`).Scan(&filled, &copied); err != nil {
		t.Fatalf("read whether the copy is derived: %v", err)
	}
	if !copied {
		return false, nil
	}
	if !filled {
		deriveAsOfCorpusWith(t, database, asOfCorpusDerivation(t))
	}
	return true, countAsOfCorpus(t, database)
}

func asOfCorpusDerivation(t *testing.T) string {
	t.Helper()
	statements, err := os.ReadFile("testdata/asof_corpus_derive.test.sql")
	if err != nil {
		t.Fatalf("read the derivation: %v", err)
	}
	return string(statements)
}

func deriveAsOfCorpusWith(t *testing.T, database *store.Store, statements string) {
	t.Helper()
	ctx := t.Context()
	started := time.Now()
	if _, err := database.Pool.Exec(ctx, statements); err != nil {
		t.Fatalf("derive the present tables from the copy: %v", err)
	}
	t.Logf("derived the present tables from corpus.events in %v", time.Since(started).Round(time.Millisecond))
	started = time.Now()
	for _, table := range asOfCorpusDerived {
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum analyze public."+table); err != nil {
			t.Fatalf("vacuum public.%s: %v", table, err)
		}
	}
	t.Logf("vacuumed the derived tables in %v", time.Since(started).Round(time.Millisecond))
}

func countAsOfCorpus(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	counts := make(map[string]int64, len(asOfCorpusDerived))
	lines := make([]string, 0, len(asOfCorpusDerived))
	for _, table := range asOfCorpusDerived {
		var rows int64
		if err := database.Pool.QueryRow(t.Context(), "select count(*) from public."+table).Scan(&rows); err != nil {
			t.Fatalf("count public.%s: %v", table, err)
		}
		counts[table] = rows
		lines = append(lines, fmt.Sprintf("%s %d", table, rows))
	}
	t.Logf("tables derived from the copy of the event log (testdata/asof_corpus_derive.test.sql), with their rows: %s",
		strings.Join(lines, ", "))
	return counts
}

type eventKeyStatements struct {
	mu   sync.Mutex
	sent []pgx.TraceQueryStartData
}

func (s *eventKeyStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "_event_keys(") {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.sent = append(s.sent, data)
	}
	return ctx
}

func (*eventKeyStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *eventKeyStatements) take() []pgx.TraceQueryStartData {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent := s.sent
	s.sent = nil
	return sent
}

func TestAPastReadCallsTheEventFunctionsAsOftenForManyItemsAsForFew(t *testing.T) {
	t.Parallel()
	statements := &eventKeyStatements{}
	handler, database, _ := newTestServer(t, testServerOptions{tracer: statements})
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee, created_at) values ('KEYS', 'Calls at a cut', 'alice', '2026-10-01')`)
	write := func(first, last int) {
		t.Helper()
		for _, statement := range []string{
			`insert into issues (key, project_key, number, title, rank, created_by, created_at, updated_at)
				select 'KEYS-' || n, 'KEYS', n, 'Issue ' || n, lpad(n::text, 4, '0'), '{"kind":"user","id":"alice"}', '2026-10-02', '2026-10-02'
				from generate_series($1::int, $2::int) n`,
			`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				select 'KEYS-' || n, 1, 'issue.created', '{"kind":"user","id":"alice"}', jsonb_build_object('key', 'KEYS-' || n, 'title', 'Issue ' || n,
					'status', 'todo', 'labels', '[]'::jsonb, 'priority', 2, 'rank', lpad(n::text, 4, '0'), 'updated_at', '2026-10-02T00:00:00Z'), false, '2026-10-02'
				from generate_series($1::int, $2::int) n`,
			`insert into asks (id, issue_key, author, question, created_at)
				select md5(place || '-ask-' || n)::uuid, case place when 'own' then 'KEYS-' || n else 'KEYS-1' end, '{"kind":"session","id":"asker"}',
					'Question ' || n || ' of ' || place, '2026-10-03'
				from generate_series($1::int, $2::int) n, unnest(array['own', 'first']) place`,
			`insert into comments (id, issue_key, ask_id, reply_to, author, body, created_at)
				select md5(reply || a.id::text)::uuid, a.issue_key, case reply when 1 then a.id end, case reply when 2 then md5(1 || a.id::text)::uuid end,
					'{"kind":"session","id":"replier"}', 'Reply ' || reply, '2026-11-20'
				from asks a, generate_series(1, 2) reply
				where substring(a.question from '[0-9]+')::int between $1::int and $2::int
				order by reply`,
			`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, reply_id, created_at)
				select md5(1 || a.id::text)::uuid, 'session:asker', 1, 'btw', 'asker', 'envelope', 'sent', md5(2 || a.id::text)::uuid, '2026-11-20'
				from asks a where substring(a.question from '[0-9]+')::int between $1::int and $2::int`,
			`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				select written.issue_key, 100 * $2::int + row_number() over (partition by written.issue_key order by written.at, written.id), written.type, written.author,
					written.payload || jsonb_build_object('id', written.id, 'issue_key', written.issue_key, 'author', written.author), false, written.at
				from (
					select a.id, a.issue_key, 'ask.opened' as type, a.author, a.created_at as at, a.question as named,
						jsonb_build_object('question', a.question, 'options', '[]'::jsonb, 'state', 'open') as payload
					from asks a
					union all
					select c.id, c.issue_key, 'comment.created', c.author, c.created_at, a.question, jsonb_build_object('ask_id', c.ask_id, 'reply_to', c.reply_to, 'body', c.body)
					from comments c left join comments parent on parent.id = c.reply_to join asks a on a.id = coalesce(c.ask_id, parent.ask_id)
				) written
				where substring(written.named from '[0-9]+')::int between $1::int and $2::int`,
		} {
			exec(statement, first, last)
		}
		for _, table := range []string{"issues", "asks", "comments", "comment_deliveries", "events"} {
			if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum analyze "+table); err != nil {
				t.Fatalf("vacuum analyze %s: %v", table, err)
			}
		}
	}
	const cut = "as_of=2026-12-20T00:00:00Z"
	const inbox = "/api/v1/inbox?" + cut
	const issuesList = "/api/v1/issues?" + cut
	const beforeTheReplies = "as_of=2026-11-18T00:00:00Z"
	reads := []struct{ target, item string }{
		{inbox, "Question %d of own"},
		{"/api/v2/me/inbox?" + cut, "Question %d of own"},
		{"/api/v1/inbox?" + beforeTheReplies, "Question %d of own"},
		{"/api/v2/me/inbox?" + beforeTheReplies, "Question %d of own"},
		{"/api/v1/asks/open?project=KEYS&" + cut, "Question %d of own"},
		{issuesList, "Issue %d"},
	}
	work := func(target, item string) (calls, listRows map[string]int, eventsByID int) {
		t.Helper()
		statements.take()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), item) {
			t.Fatalf("GET %s: status=%d, want %q in the answer: %s", target, response.Code, item, response.Body.String())
		}
		calls, listRows = map[string]int{}, map[string]int{}
		for _, statement := range statements.take() {
			nodes := explaintest.Nodes(t, explaintest.AnalyzedPlanUnder(t, t.Context(), database.Pool, statement.SQL, requestSettings, statement.Args...))
			for _, node := range nodes {
				if strings.HasSuffix(node.FunctionName, "_event_keys") {
					calls[node.FunctionName] += int(node.Loops)
				}
				if node.Index == "events_pkey" {
					eventsByID += int(node.Loops * node.Rows)
				}
				if node.CTE != "" {
					rows := node.Loops * (node.Rows + node.RowsRemovedByFilter)
					if node.Parent >= 0 && nodes[node.Parent].Type == "Aggregate" {
						rows = max(rows, nodes[node.Parent].Loops*nodes[node.Parent].Rows)
					}
					listRows[node.CTE] += int(rows)
				}
			}
		}
		return calls, listRows, eventsByID
	}
	const few, many = 4, 40
	write(1, few)
	callsForFew, listRowsForFew := map[string]map[string]int{}, map[string]map[string]int{}
	for _, read := range reads {
		callsForFew[read.target], listRowsForFew[read.target], _ = work(read.target, fmt.Sprintf(read.item, few))
	}
	write(few+1, many)
	for _, read := range reads {
		calls, listRows, eventsByID := work(read.target, fmt.Sprintf(read.item, many))
		if asks := 2 * many; read.target == issuesList && eventsByID != asks {
			t.Errorf("GET %s reads %d events by their id for %d asks of one event each, want each event once", read.target, eventsByID, asks)
		}
		if lists := calls["dispatch_ask_state_event_keys"]; read.target == inbox && lists > 6 {
			t.Errorf("GET %s lists the events of its asks %d times, want at most 6", read.target, lists)
		}
		if len(calls) == 0 || !maps.Equal(calls, callsForFew[read.target]) {
			t.Errorf("GET %s calls the event functions %v times for %d issues with two asks each and %v times for %d, want the same calls",
				read.target, calls, many, callsForFew[read.target], few)
		}
		for list, rows := range listRows {
			forFew := listRowsForFew[read.target][list]
			if most := 2 * many / few * max(forFew, many); rows > most {
				t.Errorf("GET %s reads %d rows of its list %s for %d issues with two asks each and %d for %d, want at most %d: it reads the list again for each item",
					read.target, rows, list, many, forFew, few, most)
			}
		}
	}
}

func TestAPastReadShowsNothingOfAProjectMadePrivateSince(t *testing.T) {
	t.Parallel()
	const outside = "bob"
	rig := newPrivateProjectRig(t, testServerOptions{})
	hidden := rig.issue(t, privateTestProject, "Hidden title", nil)
	open := rig.issue(t, brokerTestProject, "Open title", nil)
	for issue, word := range map[string]string{hidden: "Hidden", open: "Open"} {
		ask := seededID(t, rig.brokerTokenRig, "ask", "/api/v1/issues/"+issue+"/asks", map[string]any{"question": word + " question?", "asked_of": outside})
		reply := seededID(t, rig.brokerTokenRig, "comment", "/api/v1/issues/"+issue+"/comments", map[string]any{"body": word + " reply", "ask_id": ask})
		seededID(t, rig.brokerTokenRig, "comment", "/api/v1/issues/"+issue+"/comments", map[string]any{"body": word + " answer to the reply", "reply_to": reply})
	}
	awaitBackgroundWrites(t, rig.served)
	cut := databaseCut(t, rig.database)
	awaitDatabasePast(t, rig.database, cut.Time())
	at := "as_of=" + url.QueryEscape(cut.String())
	reads := []struct {
		target string
		words  []string
	}{
		{"/api/v1/inbox?" + at, []string{"Hidden title", "Hidden question?", "Hidden reply", "Hidden answer to the reply"}},
		{"/api/v2/me/inbox?" + at, []string{"Hidden title", "Hidden question?", "Hidden reply", "Hidden answer to the reply"}},
		{"/api/v1/issues?" + at, []string{"Hidden title"}},
		{"/api/v1/asks/open?project=" + privateTestProject + "&" + at, []string{"Hidden title", "Hidden question?"}},
		{"/api/v1/issues/" + hidden + "/asks?" + at, []string{"Hidden question?"}},
	}
	as := func(login, target string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(withPerson(brokerRequest(t, http.MethodGet, target, nil, "", ""), login))
	}
	for _, read := range reads {
		before := as(outside, read.target)
		for _, word := range read.words {
			if !strings.Contains(before.Body.String(), word) {
				t.Errorf("control: while every project is public, GET %s by %s answers %d without %q: %s", read.target, outside, before.Code, word, before.Body.String())
			}
		}
	}
	rig.makePrivate(t)
	for _, read := range reads {
		after := as(outside, read.target)
		if strings.Contains(after.Body.String(), "Hidden") || after.Code == http.StatusOK && strings.Contains(after.Body.String(), hidden) {
			t.Errorf("GET %s by %s, who is outside the private project, answers %d: %s", read.target, outside, after.Code, after.Body.String())
		}
		if public := strings.HasPrefix(read.target, "/api/v1/inbox?") || strings.HasPrefix(read.target, "/api/v2/me/inbox?") || strings.HasPrefix(read.target, "/api/v1/issues?"); public &&
			(after.Code != http.StatusOK || !strings.Contains(after.Body.String(), "Open title")) {
			t.Errorf("GET %s by %s answers %d without the public project's issue: %s", read.target, outside, after.Code, after.Body.String())
		}
	}
	for _, target := range []string{"/api/v1/inbox?" + at, "/api/v1/issues?" + at, "/api/v1/issues/" + hidden + "/asks?" + at} {
		if owner := as(brokerTestPerson, target); owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), "Hidden") {
			t.Errorf("GET %s by the private project's owner answers %d without its issue: %s", target, owner.Code, owner.Body.String())
		}
	}
}
