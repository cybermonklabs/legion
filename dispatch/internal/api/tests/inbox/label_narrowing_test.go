//go:build testhooks

package inbox_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
)

// The issues and picks are those of the Inbox page's Labels test (inbox-filter-fields.test.ts), so
// the server and the page keep the same rows: every picked label, whatever its case.
var labeledIssues = []struct {
	name   string
	labels []string
}{
	{"1", []string{"Frontend", "ops"}},
	{"2", []string{"frontend", "Backend"}},
	{"t1", []string{"Backend"}},
	{"3", []string{}},
	{"4", []string{"none"}},
	{"k1", []string{"Ops", "frontend"}},
}

var labelPicks = []struct {
	picked []string
	kept   []string
}{
	{[]string{"frontend", "BACKEND"}, []string{"2"}},
	{[]string{"Backend"}, []string{"2", "t1"}},
	{[]string{"OPS", "Frontend"}, []string{"1", "k1"}},
	{[]string{"none"}, []string{"4"}},
	{[]string{"nothing carries this"}, []string{}},
	{nil, []string{"1", "2", "t1", "3", "4", "k1", "document", "agent"}},
}

type labeledHistory struct {
	handler http.Handler
	// names maps a dismissed thread's id, or an answered ask's id, to its issue's example name.
	names map[string]string
	// unlabeled is the issue that carries no label, and its ask.
	unlabeled, unlabeledAsk string
	database                *store.Store
}

type labeledAnswers struct {
	Items []struct {
		AskID  string   `json:"ask_id"`
		Labels []string `json:"labels"`
	} `json:"items"`
	Total int `json:"total"`
}

type labeledThreads struct {
	Items []struct {
		ThreadID string   `json:"thread_id"`
		Labels   []string `json:"labels"`
	} `json:"items"`
}

// labelsOfExample is what an item of the example name carries: its issue's labels, and an empty
// list for the document and the agent thread, which have no issue.
func labelsOfExample(name string) []string {
	for _, example := range labeledIssues {
		if example.name == name {
			return example.labels
		}
	}
	return []string{}
}

// seedLabeledHistory gives alice, for each example issue, an answered ask and a dismissed thread,
// and an answered ask and a dismissed thread on a document of no issue, and a dismissed agent
// thread. The first example is the newest of each.
func seedLabeledHistory(t *testing.T) labeledHistory {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	history := labeledHistory{handler: handler, database: database, names: map[string]string{}}
	apitest.CreateTestProject(t, handler, "TEST")

	agentRoot, _ := apitest.AgentThread(t, handler, "btw", "Deploy is tonight.", "Noted.")
	history.names[agentRoot.ID] = "agent"
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n\nStep one.\n")
	documentThread := apitest.SeedUnreadThread(t, handler, "/api/v1/artifacts/"+document.ID+"/comments", "Does step one still hold?")
	history.names[documentThread] = "document"
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks",
		map[string]any{"question": "Is the runbook current?", "actor": apitest.SessionActor()})
	if created.Code != http.StatusCreated {
		t.Fatalf("ask on the document: status=%d body=%s", created.Code, created.Body.String())
	}
	documentAsk := apitest.DecodeBody[model.Ask](t, created)
	history.names[documentAsk.ID] = "document"
	answerAsAlice(t, handler, documentAsk.ID)
	testserver.DismissV2(t, handler, database, "alice", apitest.MessageV2(agentRoot.ID))
	testserver.DismissV2(t, handler, database, "alice", apitest.ThreadV2(documentThread))

	for index := len(labeledIssues) - 1; index >= 0; index-- {
		example := labeledIssues[index]
		issue := apitest.CreateAnswerListIssue(t, handler, "Labeled "+example.name)
		patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"labels": example.labels}, "alice")
		if patched.Code != http.StatusOK {
			t.Fatalf("label %s %v: status=%d body=%s", issue.Key, example.labels, patched.Code, patched.Body.String())
		}
		thread := apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Thread of "+example.name)
		history.names[thread] = example.name
		ask := apitest.CreateAnswerListAsk(t, handler, issue.Key, "Question of "+example.name)
		history.names[ask.ID] = example.name
		if len(example.labels) == 0 {
			history.unlabeled, history.unlabeledAsk = issue.Key, ask.ID
		}
		answerAsAlice(t, handler, ask.ID)
		testserver.DismissV2(t, handler, database, "alice", apitest.ThreadV2(thread))
	}
	return history
}

func answerAsAlice(t *testing.T, handler http.Handler, askID string) {
	t.Helper()
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{"text": "Recorded answer"}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer %s: status=%d body=%s", askID, answered.Code, answered.Body.String())
	}
}

func labelQuery(picked []string) string {
	query := ""
	for _, label := range picked {
		query += "&label=" + url.QueryEscape(label)
	}
	return query
}

func (history labeledHistory) dismissedNames(t *testing.T, query string) []string {
	t.Helper()
	page := apitest.GetMyThreadsV2(t, history.handler, "alice", "?kind=reply,agent&state=dismissed"+query)
	names := []string{}
	for _, row := range page.Items {
		names = append(names, history.nameOf(row.ThreadID))
	}
	return names
}

func (history labeledHistory) answeredNames(t *testing.T, query string) ([]string, int) {
	t.Helper()
	response := apitest.DispatchRequest(t, history.handler, http.MethodGet, "/api/v2/me/answers?"+strings.TrimPrefix(query, "&"), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/me/answers?%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[labeledAnswers](t, response)
	names := []string{}
	for _, item := range page.Items {
		names = append(names, history.nameOf(item.AskID))
	}
	return names, page.Total
}

func (history labeledHistory) nameOf(id string) string {
	if name, known := history.names[id]; known {
		return name
	}
	return "unseeded " + id
}

// TestMyDismissedThreadsAndAnswersKeepWhatCarriesEveryPickedLabelWhateverItsCase reads both
// lists that Done shows under each pick of the Inbox page's examples.
func TestMyDismissedThreadsAndAnswersKeepWhatCarriesEveryPickedLabelWhateverItsCase(t *testing.T) {
	t.Parallel()
	history := seedLabeledHistory(t)
	for _, pick := range labelPicks {
		query := labelQuery(pick.picked)
		threads := pick.kept
		answers := slices.DeleteFunc(slices.Clone(pick.kept), func(name string) bool { return name == "agent" })
		if got := history.dismissedNames(t, query); !slices.Equal(got, threads) {
			t.Errorf("dismissed threads under %q: %v, want %v", pick.picked, got, threads)
		}
		if got, total := history.answeredNames(t, query); !slices.Equal(got, answers) || total != len(answers) {
			t.Errorf("answers under %q: %v of total %d, want %v", pick.picked, got, total, answers)
		}
	}

	threads := apitest.DispatchRequest(t, history.handler, http.MethodGet, "/api/v2/me/threads?kind=reply,agent&state=dismissed", nil, "alice")
	for _, item := range apitest.DecodeBody[labeledThreads](t, threads).Items {
		if name, want := history.nameOf(item.ThreadID), labelsOfExample(history.nameOf(item.ThreadID)); item.Labels == nil || !slices.Equal(item.Labels, want) {
			t.Errorf("dismissed thread %s carries labels %#v, want %#v", name, item.Labels, want)
		}
	}
	answered := apitest.DispatchRequest(t, history.handler, http.MethodGet, "/api/v2/me/answers", nil, "alice")
	for _, item := range apitest.DecodeBody[labeledAnswers](t, answered).Items {
		if name, want := history.nameOf(item.AskID), labelsOfExample(history.nameOf(item.AskID)); item.Labels == nil || !slices.Equal(item.Labels, want) {
			t.Errorf("answer %s carries labels %#v, want %#v", name, item.Labels, want)
		}
	}
	if got := apitest.GetMyThreadsV2(t, history.handler, "alice", "?kind=agent&state=dismissed&label=ops"); len(got.Items) != 0 {
		t.Errorf("agent threads under a label: %d rows, want none", len(got.Items))
	}
	for _, target := range []string{"/api/v2/me/threads?state=dismissed&label=", "/api/v2/me/answers?label=%20"} {
		refused := apitest.DispatchRequest(t, history.handler, http.MethodGet, target, nil, "alice")
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"LABELS_INPUT"`) {
			t.Errorf("GET %s: status=%d body=%s, want 400 LABELS_INPUT", target, refused.Code, refused.Body.String())
		}
	}
}

const labeledPastFirstPage = 60

// TestALabelFindsTheOnlyDismissedThreadAndAnswerPastTheFirstUnfilteredPage puts 60 newer dismissed
// threads and answers of the issue that carries no label above everything else, so the one match
// of none is past the first page that no label narrows, and the labeled read still answers it.
func TestALabelFindsTheOnlyDismissedThreadAndAnswerPastTheFirstUnfilteredPage(t *testing.T) {
	t.Parallel()
	history := seedLabeledHistory(t)
	issue := history.unlabeled
	seedNewerUnlabeledThreads(t, history, labeledPastFirstPage)
	apitest.SeedExec(t, history.database, "60 newer replies of alice to the ask that carries no label", `
		insert into comments (issue_key, ask_id, author, body, turn, created_at)
		select $1, $2::uuid, '{"kind":"user","id":"alice"}', 'Newer reply ' || g, 'human', now() + make_interval(secs => g)
		from generate_series(1, $3::int) g`, issue, history.unlabeledAsk, labeledPastFirstPage)

	if first := history.dismissedNames(t, "&limit=50"); len(first) != 50 || slices.Contains(first, "4") {
		t.Fatalf("the first unfiltered page of dismissed threads: %v, want 50 rows without 4", first)
	}
	if got := history.dismissedNames(t, "&limit=50&label=none"); !slices.Equal(got, []string{"4"}) {
		t.Errorf("dismissed threads under none: %v, want [4]", got)
	}
	if first, total := history.answeredNames(t, "&limit=50"); len(first) != 50 || slices.Contains(first, "4") || total != 7+labeledPastFirstPage {
		t.Fatalf("the first unfiltered page of answers: %v of total %d, want 50 rows without 4 of %d", first, total, 7+labeledPastFirstPage)
	}
	if got, total := history.answeredNames(t, "&limit=50&label=NONE"); !slices.Equal(got, []string{"4"}) || total != 1 {
		t.Errorf("answers under NONE: %v of total %d, want [4] of 1", got, total)
	}
}

func seedNewerUnlabeledThreads(t *testing.T, history labeledHistory, count int) {
	t.Helper()
	apitest.SeedExec(t, history.database, fmt.Sprintf("%d newer threads of the issue that carries no label", count), `
		with roots as (
			insert into comments (issue_key, author, body, created_at)
			select $1, '{"kind":"user","id":"alice"}', 'Newer root ' || g, now() + make_interval(secs => 2 * g)
			from generate_series(1, $2::int) g
			returning id, body, created_at
		)
		insert into comments (issue_key, author, body, reply_to, created_at)
		select $1, '{"kind":"user","id":"bob"}', replace(roots.body, ' root ', ' reply '), roots.id, roots.created_at + interval '1 second'
		from roots`, history.unlabeled, count)
	apitest.SeedExec(t, history.database, "dismiss them after everything else", `
		update user_threads u set dismissed_at = now() + make_interval(mins => 10) + make_interval(secs => c.n)
		from (select id, row_number() over (order by created_at) as n from comments where body like 'Newer root %') c
		where u.login = 'alice' and u.thread_id = c.id`)
}

const labeledPile = 1_000

const labeledPageNarrowing = "and exists (select 1 from issues i where i.key = u.issue_key and "

// TestALabelNoIssueCarriesReadsNoPileOfDismissedThreadsWhereConnectionsPlanForAnyValue reads the
// dismissed threads under a label that no issue carries, with 1,000 dismissed threads, on a server
// whose connections plan each statement for any value (plan_cache_mode = force_generic_plan), as a
// connection comes to after some reads of one statement. That plan walks every dismissed thread to
// fill a page that none fills. The test runs again, in one transaction on such a connection, each
// setting the read sent before its page statement and then that statement, with the same values,
// and counts its buffers: fewer than a tenth of the threads. The control runs the statement without
// those settings, and must read a buffer or more for each thread.
func TestALabelNoIssueCarriesReadsNoPileOfDismissedThreadsWhereConnectionsPlanForAnyValue(t *testing.T) {
	t.Parallel()
	history := seedLabeledHistory(t)
	seedNewerUnlabeledThreads(t, history, labeledPile)
	ctx := context.Background()
	if err := testdb.ExecSetupMaintenance(ctx, history.database.Pool, "vacuum analyze"); err != nil {
		t.Fatalf("analyze the seed: %v", err)
	}
	trace := &apitest.DismissedScaleTrace{}
	generic := &store.Store{Pool: storetest.Traced(t, history.database.Pool, trace, map[string]string{"plan_cache_mode": "force_generic_plan"})}
	generic.FileSearch = history.database.FileSearch
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: generic})

	target := "/api/v2/me/threads?kind=reply&state=dismissed&limit=50" + labelQuery([]string{"nothing carries this"})
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), apitest.DismissedScaleTraced{}, true)))
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if page := apitest.DecodeBody[labeledThreads](t, response); len(page.Items) != 0 {
		t.Fatalf("GET %s answered %d threads, want none", target, len(page.Items))
	}
	sent := trace.Take()
	index := slices.IndexFunc(sent, func(statement apitest.DismissedScaleSent) bool {
		return strings.Contains(statement.Sql, labeledPageNarrowing)
	})
	if index == -1 {
		t.Fatalf("GET %s sent no statement that narrows a page by label, of %d statements", target, len(sent))
	}
	page := sent[index]
	if page.Err != nil {
		t.Fatalf("the page statement of GET %s failed: %v", target, page.Err)
	}
	var settings []apitest.DismissedScaleSent
	for _, statement := range sent[:index] {
		if strings.Contains(statement.Sql, "set_config(") {
			settings = append(settings, statement)
		}
	}

	connection, err := generic.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection of the server that plans for any value: %v", err)
	}
	defer connection.Release()
	read := labeledPageBuffers(t, connection.Conn(), "the page statement after the read's settings", settings, page)
	alone := labeledPageBuffers(t, connection.Conn(), "the page statement on its own", nil, page)
	t.Logf("with %d dismissed threads, the page statement read %.0f buffers after the %d settings the read sent before it, and %.0f on its own",
		labeledPile, read, len(settings), alone)
	if alone < labeledPile {
		t.Fatalf("the page statement on its own read %.0f buffers with %d dismissed threads, want %d or more: the control does not walk the pile, so the read proves nothing",
			alone, labeledPile, labeledPile)
	}
	if read >= labeledPile/10 {
		t.Errorf("the page statement after the read's settings read %.0f buffers with %d dismissed threads, want fewer than %d",
			read, labeledPile, labeledPile/10)
	}
}

func labeledPageBuffers(t *testing.T, connection *pgx.Conn, name string, settings []apitest.DismissedScaleSent, page apitest.DismissedScaleSent) float64 {
	t.Helper()
	ctx := context.Background()
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting.Sql, apitest.DismissedScaleArgs(setting.Args)...); err != nil {
			t.Fatalf("%s: run the setting %q again: %v", name, setting.Sql, err)
		}
	}
	described, err := tx.Prepare(ctx, "labeled_page", page.Sql)
	if err != nil {
		t.Fatalf("%s: prepare: %v", name, err)
	}
	defer func() {
		if err := connection.Deallocate(ctx, "labeled_page"); err != nil {
			t.Errorf("%s: deallocate: %v", name, err)
		}
	}()
	explain := "explain (analyze, buffers, format json) execute labeled_page" +
		apitest.DismissedScaleLiterals(t, connection, name, described.ParamOIDs, apitest.DismissedScaleArgs(page.Args))
	var raw []byte
	if err := tx.QueryRow(ctx, explain).Scan(&raw); err != nil {
		t.Fatalf("%s: explain: %v", name, err)
	}
	var plans []struct {
		Plan apitest.AnalyzedNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("%s: read the plan: %d plans, %v", name, len(plans), err)
	}
	return plans[0].Plan.SharedHitBlocks + plans[0].Plan.SharedReadBlocks
}
