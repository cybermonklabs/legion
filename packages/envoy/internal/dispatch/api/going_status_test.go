package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The status tests (c15): a status question is answered from what Dispatch stores, through the
// read tools, with no agent messaged, and the run says how fresh the roster it read was in a
// roster frame - live from Dispatch's copy of the listener's list, stored where the listener is
// unavailable, and live again once a refilling listener's Retry-After has been waited out.

// statusListener is a fake Envoy listener that records every request it is sent and answers GET
// /v1/sessions with what answer returns for that call, numbered from one.
type statusListener struct {
	url    string
	mu     sync.Mutex
	calls  []string
	at     []time.Time
	answer func(call int, w http.ResponseWriter)
}

func newStatusListener(t *testing.T, answer func(call int, w http.ResponseWriter)) *statusListener {
	t.Helper()
	listener := &statusListener{answer: answer}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listener.mu.Lock()
		listener.calls = append(listener.calls, r.Method+" "+r.URL.Path)
		listener.at = append(listener.at, time.Now())
		call := 0
		for _, each := range listener.calls {
			if each == "GET /v1/sessions" {
				call++
			}
		}
		listener.mu.Unlock()
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		listener.answer(call, w)
	}))
	testcleanup.Add(t, server.Close)
	listener.url = server.URL
	return listener
}

// requests is every request the listener was sent, and when.
func (l *statusListener) requests() ([]string, []time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls), slices.Clone(l.at)
}

// statusSessions is the listener's list of the fixture's two sessions.
const statusSessions = `[
	{"session_id":"ses-a","title":"Planner","last_seen":200,"state":"live"},
	{"session_id":"ses-b","title":"Worker","last_seen":100,"state":"live"}
]`

// seedStatusFixture seeds project ACME (its components and issues, seedDeliveryIssueFacts), an
// open ask ses-a asked on ACME-1, a claim ses-claim holds on ACME-3, and events of both sessions.
func seedStatusFixture(t *testing.T, rig blockRig) {
	t.Helper()
	seedDeliveryIssueFacts(t, rig.database)
	rig.seed(t,
		`update issues set claimed_by = '{"kind":"session","id":"ses-claim"}', claimed_at = now() where key = 'ACME-3'`,
		`insert into asks (issue_key, author, question, state) values ('ACME-1', '{"kind":"session","id":"ses-a"}', 'Which component?', 'open')`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('ACME-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false, now() - interval '7 days'),
			('ACME-1', 2, 'comment.created', '{"kind":"session","id":"ses-a"}', '{}', false, now() - interval '1 hour'),
			('ACME-3', 1, 'issue.claimed', '{"kind":"session","id":"ses-claim"}', '{}', false, now() - interval '2 hours')`,
	)
}

// toolResults is each read tool's answer as the model was handed it, by tool name, read off the
// call that followed the tool calls.
func toolResults(t *testing.T, model *goingtest.Model) map[string]going.Read {
	t.Helper()
	requests := model.Requests()
	if len(requests) < 2 {
		t.Fatalf("the model served %d calls, want the tool calls answered in a second", len(requests))
	}
	names := map[string]string{}
	results := map[string]going.Read{}
	for _, message := range requests[1].Messages {
		for _, call := range message.ToolCalls {
			names[call.ID] = call.Name
		}
		if message.Role != "tool" {
			continue
		}
		// A read's result is its note that what follows is stored data, then the read's JSON.
		_, content, _ := strings.Cut(message.Content, "\n")
		var read going.Read
		if err := json.Unmarshal([]byte(content), &read); err != nil {
			t.Fatalf("the %s result %q is no read: %v", names[message.ToolCallID], message.Content, err)
		}
		results[names[message.ToolCallID]] = read
	}
	return results
}

// rosterFrameOf is the run's roster frame, failing the test where it stored none.
func rosterFrameOf(t *testing.T, frames []goingEvent) goingRosterFrame {
	t.Helper()
	var roster goingRosterFrame
	if !frameData(t, frames, contracts.GoingEventRoster, &roster) {
		t.Fatalf("the run stored %v, want a roster frame: it read the roster", frameNames(frames))
	}
	return roster
}

// "Summarise this project" is answered from stored data: the roster, each session's open asks and
// last activity, and the claim holder the listener lists no more after them, gone; the issues'
// progress, the per-component counts and the project's events, each as the route that serves it
// answers. No agent is messaged - the listener is sent nothing but the session list, which here
// is not even asked for, and no message is recorded - the answer is prose with no block, and the
// roster frame says how old Dispatch's copy of the listener's list was: the stored copy was read
// three seconds before the run.
func TestGoingStatusSummaryIsAnsweredFromStoredDataWithNoAgentMessaged(t *testing.T) {
	t.Parallel()
	listener := newStatusListener(t, func(_ int, w http.ResponseWriter) { _, _ = w.Write([]byte(statusSessions)) })
	rig := newBlockRig(t, testServerOptions{envoyURL: listener.url},
		goingtest.Reply{ToolCalls: []goingtest.ToolCall{
			{ID: "call_roster", Name: going.ReadRoster, Arguments: `{}`},
			{ID: "call_progress", Name: going.ReadProgress, Arguments: `{}`},
			{ID: "call_architecture", Name: going.ReadArchitecture, Arguments: `{}`},
			{ID: "call_activity", Name: going.ReadProjectActivity, Arguments: `{"weeks":4}`},
		}},
		goingtest.Reply{Final: &goingtest.Final{Answer: "ACME has three issues; [Ship widgets](/issues/ACME-1) is open."}},
	)
	seedStatusFixture(t, rig)
	// Dispatch's copy of the listener's list, as a fetch three seconds ago stored it, fresh for
	// a minute: the run reads this copy and asks the listener nothing.
	rig.seed(t, `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '`+statusSessions+`', now() - interval '3 seconds', now() + interval '1 minute')`)

	frames := storedGoingFrames(t, rig.goingRoutesRig, askRun(t, rig.goingRoutesRig, "alice", map[string]any{
		"words": "summarise this project", "project": "ACME", "context": map[string]any{"path": "/projects/ACME", "project": "ACME"},
	}))
	names := frameNames(frames)
	if names[len(names)-1] != contracts.GoingEventEnd || slices.Contains(names, contracts.GoingEventBlock) {
		t.Fatalf("the run stored %v, want prose and links ending with an answer and no block", names)
	}
	roster := rosterFrameOf(t, frames)
	if roster.Source != goingRosterLive || roster.AgeMS < 3000 || roster.AgeMS > 3000+20000 {
		t.Errorf("roster frame = %+v, want the live copy about three seconds old", roster)
	}
	if !slices.Contains(names, contracts.GoingEventItem) {
		t.Errorf("the run stored %v, want the issue the progress read named linked", names)
	}

	reads := toolResults(t, rig.model)
	agents := decodeBody[[]agentResponse](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents", nil, "alice"))
	sessions := reads[going.ReadRoster].Tables["sessions"]
	if len(agents) != 2 || len(sessions) != len(agents)+1 {
		t.Fatalf("the roster read %v, want the %d sessions GET /api/v1/agents lists, then ses-claim, gone", sessions, len(agents))
	}
	if gone := sessions[len(agents)]; gone["session_id"] != "ses-claim" || gone["state"] != "gone" {
		t.Errorf("the roster read's last row %v, want ses-claim, gone with its claim of ACME-3", gone)
	}
	for index, agent := range agents {
		row := sessions[index]
		activity, _ := row["last_activity"].(string)
		wantActivity := ""
		if agent.LastActivity != nil {
			wantActivity = *agent.LastActivity
		}
		if row["session_id"] != agent.SessionID || number(t, row["open_asks"]) != agent.OpenAsks || activity != wantActivity {
			t.Errorf("roster row %d = %v, want %s with %d open asks, last active %q, as GET /api/v1/agents answers", index, row, agent.SessionID, agent.OpenAsks, wantActivity)
		}
	}

	listed := decodeBody[[]model.IssueSummary](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues?project=ACME", nil, "alice"))
	byStatus := map[string]int{}
	for _, issue := range listed {
		byStatus[issue.Status]++
	}
	statuses := reads[going.ReadProgress].Tables["statuses"]
	if len(statuses) != len(byStatus) {
		t.Errorf("the progress read counts %v, want the statuses GET /api/v1/issues lists: %v", statuses, byStatus)
	}
	for _, row := range statuses {
		if status, _ := row["status"].(string); number(t, row["count"]) != byStatus[status] {
			t.Errorf("the progress read counts %v, want %d %s issues as GET /api/v1/issues lists", row, byStatus[status], status)
		}
	}

	tree := decodeBody[model.ArchitectureTree](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/projects/ACME/architecture", nil, "alice"))
	components := reads[going.ReadArchitecture].Tables["components"]
	if len(components) != len(tree.Components) {
		t.Fatalf("the architecture read %v, want the %d components the route answers", components, len(tree.Components))
	}
	for index, component := range tree.Components {
		row := components[index]
		if row["id"] != component.ID || number(t, row["done"]) != component.Done || number(t, row["total"]) != component.Total ||
			number(t, row["own_total"]) != component.OwnTotal {
			t.Errorf("component row %d = %v, want %+v's counts as the architecture route answers", index, row, component)
		}
	}

	activity := decodeBody[projectActivity](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/projects/ACME/activity?weeks=4", nil, "alice"))
	weeks := reads[going.ReadProjectActivity].Tables["weeks"]
	if len(weeks) != len(activity.Weeks) {
		t.Fatalf("the activity read %v, want the %d weeks the route answers", weeks, len(activity.Weeks))
	}
	for index, week := range activity.Weeks {
		if weeks[index]["week"] != week.Week || number(t, weeks[index]["events"]) != week.Events {
			t.Errorf("activity week %d = %v, want %s: %d as the activity route answers", index, weeks[index], week.Week, week.Events)
		}
	}

	calls, _ := listener.requests()
	for _, call := range calls {
		if call != "GET /v1/sessions" {
			t.Errorf("the listener was sent %q: a status answer sends no agent anything", call)
		}
	}
	var messages int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from messages`).Scan(&messages); err != nil || messages != 0 {
		t.Errorf("Dispatch holds %d messages (%v) after the status answer, want none", messages, err)
	}
}

// When GET /api/v1/agents answers 503 ENVOY_UNAVAILABLE the answer is served from the stored rows
// alone - the sessions Dispatch's own rows name, each with its open asks and last activity - and
// the roster frame says stored. An agent-status block asked for draws those stored rows.
func TestGoingStatusUnavailableRosterIsServedFromStoredRows(t *testing.T) {
	t.Parallel()
	listener := newStatusListener(t, func(_ int, w http.ResponseWriter) {
		http.Error(w, "listener restarting", http.StatusServiceUnavailable)
	})
	rig := newBlockRig(t, testServerOptions{envoyURL: listener.url},
		readCall(going.ReadRoster, `{}`),
		blockAnswer(going.BlockAgentStatus, `{"source":"read_roster","params":{}}`),
	)
	seedStatusFixture(t, rig)
	if response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents", nil, "alice"); response.Code != http.StatusServiceUnavailable ||
		!strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("GET /api/v1/agents: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", response.Code, response.Body.String())
	}

	frames, block := rig.askForBlock(t, "agent status of ACME", "ACME")
	if roster := rosterFrameOf(t, frames); roster.Source != goingRosterStored {
		t.Errorf("roster frame = %+v, want stored: the live roster was unavailable", roster)
	}
	if block == nil || block.Kind != going.BlockAgentStatus {
		t.Fatalf("block = %+v, want the agent status of the stored rows", block)
	}
	got := map[string]int{}
	for _, row := range block.Rows {
		session, _ := row["session_id"].(string)
		got[session] = number(t, row["open_asks"])
		if row["state"] != "unknown" || row["last_activity"] == nil {
			t.Errorf("stored row %v, want an unknown state and the session's last activity", row)
		}
	}
	if want := map[string]int{"ses-a": 1, "ses-claim": 0}; len(got) != len(want) || got["ses-a"] != 1 || got["ses-claim"] != 0 {
		t.Errorf("stored rows = %v, want %v: the asker of the open ask and the claim holder", got, want)
	}
}

// A run's roster read while the process drains after a shutdown, on a server with no listener
// configured, answers from the stored rows: there is no listener to ask on the run's own context,
// so the read neither asks one nor fails, and its frame says stored.
func TestGoingStatusRosterWithNoListenerDuringAShutdownIsServedFromStoredRows(t *testing.T) {
	t.Parallel()
	lifetime, shutdown := context.WithCancel(t.Context())
	shutdown()
	rig := newBlockRig(t, testServerOptions{lifetime: lifetime})
	seedStatusFixture(t, rig)

	reads := rig.served.goingRunReads(goingRequest{}, goingRunStart{reads: []string{going.ReadRoster}})
	read, err := reads.funcs[going.ReadRoster](t.Context(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("read_roster during a shutdown with no listener = %v, want the stored rows", err)
	}
	if frame, ok := reads.rosterRead(); !ok || frame.Source != goingRosterStored {
		t.Errorf("roster frame = %+v (%t), want stored: no listener is configured", frame, ok)
	}
	got := map[string]bool{}
	for _, row := range read.Tables["sessions"] {
		session, _ := row["session_id"].(string)
		got[session] = true
	}
	if len(got) != 2 || !got["ses-a"] || !got["ses-claim"] {
		t.Errorf("stored sessions = %v, want the asker of the open ask and the claim holder", got)
	}
}

// When the listener answers 503 refilling with a Retry-After, the roster read waits it out and
// reads again, and the roster frame reports the live roster.
func TestGoingStatusRefillingRosterIsWaitedOutThenLive(t *testing.T) {
	t.Parallel()
	listener := newStatusListener(t, func(call int, w http.ResponseWriter) {
		if call == 1 {
			answerListRefilling(w, "1")
			return
		}
		_, _ = w.Write([]byte(statusSessions))
	})
	rig := newBlockRig(t, testServerOptions{envoyURL: listener.url},
		readCall(going.ReadRoster, `{}`),
		goingtest.Reply{Final: &goingtest.Final{Answer: "Two sessions are live."}},
	)
	// Every read asks the listener, as routeStatusServer's do, so the read after the wait meets
	// the listener and not the refusal stored for the silence window.
	rig.served.rosters.ttl, rig.served.rosters.silenceTTL = 0, 0
	seedStatusFixture(t, rig)

	frames := storedGoingFrames(t, rig.goingRoutesRig, askRun(t, rig.goingRoutesRig, "alice", map[string]any{"words": "who is working on ACME", "project": "ACME"}))
	if roster := rosterFrameOf(t, frames); roster.Source != goingRosterLive {
		t.Errorf("roster frame = %+v, want live once the refill was waited out", roster)
	}
	calls, at := listener.requests()
	if len(calls) < 2 {
		t.Fatalf("the listener was asked %v, want the refused read and the read after it", calls)
	}
	if waited := at[1].Sub(at[0]); waited < time.Second {
		t.Errorf("the second read came %s after the refusal, want the Retry-After of 1s waited out", waited)
	}
	sessions := toolResults(t, rig.model)[going.ReadRoster].Tables["sessions"]
	if len(sessions) != 3 || sessions[2]["session_id"] != "ses-claim" {
		t.Errorf("the roster read %v, want the listener's two sessions, then ses-claim, gone with its claim", sessions)
	}
}

// Every read runs as the run's author and is held to what that author may read (decision 22): a
// credential scoped to one project is offered none of the reads that are no one project's - the
// roster and the delivery reads - and a run asked of one project reads no other, whatever project
// the model names, while a person asking of every project is offered every read.
func TestGoingStatusReadsStayInsideTheAuthorsProject(t *testing.T) {
	t.Parallel()
	rig := newBlockRig(t, testServerOptions{})
	seedActivityFixture(t, rig.database)
	person := goingCredential{cookie: true, credential: &model.Credential{Scopes: []string{model.ScopePerson, model.ScopeApprove}}}
	if got := rig.served.goingReadsFor(person, false); !slices.Equal(got, []string{going.ReadArchitecture, going.ReadDelivery, going.ReadProgress, going.ReadProjectActivity, going.ReadRoster}) {
		t.Errorf("a person is offered %v, want every read", got)
	}
	scoped := goingCredential{credential: &model.Credential{Session: "ses-scoped"}}
	if got := rig.served.goingReadsFor(scoped, true); !slices.Equal(got, []string{going.ReadArchitecture, going.ReadProgress, going.ReadProjectActivity}) {
		t.Errorf("a project-scoped credential is offered %v, want the project's own reads alone", got)
	}

	reads := rig.served.goingRunReads(goingRequest{Project: "DEMO"}, goingRunStart{reads: []string{going.ReadProgress, going.ReadProjectActivity}})
	for tool, arguments := range map[string]string{
		going.ReadProgress:        `{"project":"OTHER"}`,
		going.ReadProjectActivity: `{"project":"OTHER"}`,
	} {
		_, err := reads.funcs[tool](context.Background(), json.RawMessage(arguments))
		var refused *going.ReadRefusal
		if !errors.As(err, &refused) {
			t.Errorf("%s %s under a run asked of DEMO = %v, want it refused", tool, arguments, err)
		}
	}
	if _, err := reads.funcs[going.ReadProgress](context.Background(), json.RawMessage(`{"issue":"OTHER-1"}`)); err == nil {
		t.Error("read_progress of OTHER-1 under a run asked of DEMO answered, want it refused")
	}
	if _, err := reads.funcs[going.ReadProgress](context.Background(), json.RawMessage(`{}`)); err != nil {
		t.Errorf("read_progress naming nothing under a run asked of DEMO = %v, want DEMO read", err)
	}
}

func TestGoingUnassignedProjectReadsRespectTheAuthorScope(t *testing.T) {
	t.Parallel()
	const query = "quernstone"
	rig := newBlockRig(t, testServerOptions{embedder: &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}})
	seedActivityFixture(t, rig.database)
	rig.seedHiddenProject(t)
	rig.seed(t,
		`insert into issues (key, project_key, number, title, status, created_by, rank, parent_key)
			values ('HIDDEN-1', 'HIDDEN', 1, 'Quernstone hidden', 'done', '{"kind":"system","id":"test"}', 'U', 'DEMO-1')`,
		`update issues set parent_key = 'DEMO-1' where key = 'OTHER-1'`,
		`update issues set title = 'Quernstone ' || key where key in ('DEMO-1', 'OTHER-1')`,
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			select key, 1, 'acme/arch', 'main', 1, '{"kind":"system","id":"test"}'
			from projects where key in ('DEMO', 'OTHER', 'HIDDEN')`,
	)
	request := goingRequest{Author: model.Actor{Kind: "session", ID: "ses-scoped", Project: new("DEMO"), Proven: true}}
	reads := rig.served.goingRunReads(request, goingRunStart{
		reads: []string{going.ReadProgress, going.ReadArchitecture, going.ReadProjectActivity},
	})
	ctx := t.Context()
	requireMissing := func(t *testing.T, err error) {
		t.Helper()
		var refused *going.ReadRefusal
		if !errors.As(err, &refused) || refused.Error() != "project not found" {
			t.Errorf("read error = %v, want the common project-not-found refusal", err)
		}
	}
	for tool, read := range reads.funcs {
		t.Run(tool, func(t *testing.T) {
			for _, project := range []string{"DEMO", "OTHER"} {
				got, err := read(ctx, json.RawMessage(fmt.Sprintf(`{"project":%q}`, project)))
				if err != nil || got.Facts["project"] != project {
					t.Errorf("read %s = %v, %v; want %s", project, got.Facts, err, project)
				}
			}
			for _, project := range []string{"HIDDEN", "MISSING"} {
				_, err := read(ctx, json.RawMessage(fmt.Sprintf(`{"project":%q}`, project)))
				requireMissing(t, err)
			}
		})
	}
	// DEMO-1's children are OTHER-1, public, and HIDDEN-1, private and not the author's: the
	// issue read lists and counts OTHER-1 alone. A run asked of DEMO reads the same children as
	// a run asked of no project, since the author's scope, not the project the run was asked
	// of, is what leaves a child out.
	askedOfDemo := rig.served.goingRunReads(goingRequest{Project: "DEMO", Author: request.Author},
		goingRunStart{reads: []string{going.ReadProgress}})
	for _, run := range []struct {
		name         string
		readProgress going.ReadFunc
	}{
		{"issue and children", reads.funcs[going.ReadProgress]},
		{"issue and children asked of DEMO", askedOfDemo.funcs[going.ReadProgress]},
	} {
		t.Run(run.name, func(t *testing.T) {
			for _, key := range []string{"HIDDEN-1", "MISSING-1"} {
				_, err := run.readProgress(ctx, json.RawMessage(fmt.Sprintf(`{"issue":%q}`, key)))
				requireMissing(t, err)
			}
			got, err := run.readProgress(ctx, json.RawMessage(`{"issue":"DEMO-1"}`))
			if err != nil {
				t.Fatal(err)
			}
			if rows := got.Tables[going.TableIssues]; len(rows) != 1 || rows[0][going.FieldKey] != "OTHER-1" {
				t.Errorf("child rows = %v, want OTHER-1 alone", rows)
			}
			want := []map[string]any{{going.FieldLabel: "children", going.FieldDone: 0, going.FieldTotal: 1}}
			if bars := got.Tables[going.TableProgress]; !reflect.DeepEqual(bars, want) {
				t.Errorf("progress = %v, want only the public child counted: %v", bars, want)
			}
		})
	}
	// A query that is a bare number names the issue of that number in each project the author's
	// scope covers (searchOwnIssueKeys): DEMO-1 and OTHER-1, and not HIDDEN-1, which the lookup
	// with no scope answers too. The lookup's own rows are where its filter is held, since no hit
	// of the search can show it: the lookup has no bound, its keys reach the search statement
	// only as q.own_keys, which adds each key's own issue to the issue arm and leaves it out of
	// the arm's word match, and that statement drops every row of a project the scope does not
	// cover before it ranks, counts or pages any (searchKindsCTE's exclusion in
	// goingCoveredKeywordSearch and goingCoveredMeaningSearch).
	t.Run("number lookup", func(t *testing.T) {
		for _, lookup := range []struct {
			scope string
			want  []string
		}{
			{"", []string{"DEMO-1", "HIDDEN-1", "OTHER-1"}},
			{"DEMO", []string{"DEMO-1", "OTHER-1"}},
		} {
			keys, err := rig.served.searchOwnIssueKeys(ctx, searchParameters{text: "1", goingScope: lookup.scope})
			if err != nil || !slices.Equal(keys, lookup.want) {
				t.Errorf("issues numbered 1 under the scope %q = %v, %v; want %v", lookup.scope, keys, err, lookup.want)
			}
		}
	})
	t.Run("searches and body read", func(t *testing.T) {
		scopedCaller := model.Actor{Kind: "session", ID: "ses-scoped", Owner: new("alice"), Project: new("DEMO"), Proven: true,
			Credential: &model.Credential{Session: "ses-scoped", Projects: []string{"DEMO"}}}
		hits, err := rig.served.goingSearch(goingTestOrigin(), request.Project, request.Author, scopedCaller)(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, hit := range hits {
			ids = append(ids, hit.ID)
		}
		slices.Sort(ids)
		if !slices.Equal(ids, []string{"DEMO-1", "OTHER-1"}) {
			t.Errorf("search matched %v, want the home and public issues only", ids)
		}
		for _, key := range []string{"DEMO-1", "OTHER-1", "HIDDEN-1", "MISSING-1"} {
			hit, named, err := rig.served.goingNamedHit(ctx, goingTestOrigin(), key, request.Project, request.Author, scopedCaller)
			visible := key == "DEMO-1" || key == "OTHER-1"
			if err != nil || !named || (hit != nil) != visible || (hit != nil && hit.ID != key) {
				t.Errorf("fast tier for %s = %v, %t, %v; want a key, visible=%t", key, hit, named, err, visible)
			}
		}
		rig.seed(t, `update projects set visibility = 'private', owner = 'alice' where key = 'OTHER'`)
		bodies, err := rig.served.goingBodies(request)(ctx, hits)
		own := going.Hit{Kind: "issue", ID: "DEMO-1"}.Key()
		if err != nil || len(bodies) != 1 || bodies[own] == "" {
			t.Errorf("bodies after OTHER becomes private = %v, %v; want only DEMO-1", bodies, err)
		}
	})
}

// TestAReadsIssueRowSaysThePriorityItsIssueWorksAt: a read's issue rows (issueRows) carry, beside
// each issue's own priority, the priority it works at and the issue that comes from, as the issue
// read answers them, and a short answer's table that draws the priority keeps both beside it
// though its columns name only priority: the web draws ACME-2, with no priority of its own under
// ACME-1's P0, as "P0 · from ACME-1", and ACME-3 as its own P2.
func TestAReadsIssueRowSaysThePriorityItsIssueWorksAt(t *testing.T) {
	t.Parallel()
	rows := issueRows([]model.IssueSummary{
		{Key: "ACME-2", Title: "Fit a motor", Status: "todo", ResolvedPriority: new(0), PriorityFrom: new("ACME-1")},
		{Key: "ACME-3", Title: "Polish the eyepiece", Status: "todo", Priority: new(2), ResolvedPriority: new(2)},
	})
	block, err := going.ParseBlock(going.FinalBlock{Kind: going.BlockTable, Title: "Dome work",
		Spec: `{"source":"read_progress","params":{"issue":"ACME-1"},"table":"issues","columns":["key","title","priority"]}`})
	if err != nil {
		t.Fatal(err)
	}
	data, err := block.Fill(going.Read{Tables: map[string][]map[string]any{going.TableIssues: rows}})
	if err != nil {
		t.Fatal(err)
	}
	drawn, _ := json.Marshal(data.Rows)
	if want := `[{"key":"ACME-2","priority":null,"priority_from":"ACME-1","resolved_priority":0,"title":"Fit a motor"},` +
		`{"key":"ACME-3","priority":2,"priority_from":null,"resolved_priority":2,"title":"Polish the eyepiece"}]`; string(drawn) != want {
		t.Errorf("the table of ACME-1's children draws %s, want each issue's priority beside the one it works at and where from: %s", drawn, want)
	}
}

// goingTestOrigin is the origin of an answer run's searches, for a question asked over the bar's
// POST with no caller noted on it (searchorigin.ForAnswerRun): the run's searches record under it.
func goingTestOrigin() searchorigin.Origin {
	return searchorigin.ForAnswerRun(httptest.NewRequest(http.MethodPost, "/api/v1/going/requests", nil))
}

// goingSearchIDs is the ids of what the run's search finds for query as caller, asked of no
// project, sorted.
func goingSearchIDs(t *testing.T, rig blockRig, caller model.Actor, query string) []string {
	t.Helper()
	hits, err := rig.served.goingSearch(goingTestOrigin(), "", caller.Recorded(), caller)(t.Context(), query)
	if err != nil {
		t.Fatalf("search %q as %s: %v", query, caller.ID, err)
	}
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		ids = append(ids, hit.ID)
	}
	slices.Sort(ids)
	return ids
}

// goingSearchTotal is the total the run's search answers for query as caller, asked of no
// project: what it counts, which a match it may not count must not move.
func goingSearchTotal(t *testing.T, rig blockRig, caller model.Actor, query string) int {
	t.Helper()
	found, err := rig.served.runGoingSearch(t.Context(), goingTestOrigin(), query, "", caller.Recorded(), caller, false)
	if err != nil {
		t.Fatalf("search %q as %s: %v", query, caller.ID, err)
	}
	return found.Total
}

// A scoped run's meaning search fills each meaning arm's candidates from the projects its
// author's scope covers alone (meaningCoveredProjects), so a private project the author does not
// name cannot take them: contracts.SearchKindDepth+1 issues of HIDDEN, one more than the issue
// arm takes and every one nearer the query than OTHER-2, of a public project, leave OTHER-2
// found, and the one hit the scoped search counts. The control is the same search by an author
// scoped to no project: the crowd is the arm's whole candidate set, counted, and OTHER-2 is not
// reached, which is what the scoped search answers too when its scope is applied above the arm's
// limit alone.
func TestAScopedRunsMeaningSearchFindsAPublicIssuePastAHiddenCrowd(t *testing.T) {
	t.Parallel()
	const query, crowd, visible = "wibbleflorp", "A hidden neighbour", "A visible neighbour"
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		query: queryVector(), crowd: angledVector(0.9, 1), visible: angledVector(0.5, 2),
	}}
	rig := newBlockRig(t, testServerOptions{embedder: embedder})
	seedActivityFixture(t, rig.database)
	rig.seedHiddenProject(t)
	rig.seed(t,
		fmt.Sprintf(`insert into issues (key, project_key, number, title, status, created_by, rank)
			select 'HIDDEN-' || n, 'HIDDEN', n, '%s', 'todo', '{"kind":"system","id":"test"}', lpad(n::text, 4, '0')
			from generate_series(1, %d) n`, crowd, contracts.SearchKindDepth+1),
		fmt.Sprintf(`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('OTHER-2', 'OTHER', 2, '%s', 'todo', '{"kind":"system","id":"test"}', 'V')`, visible),
	)
	processAllPending(t, rig.database, embedder)

	// The author's credential lists HIDDEN too, so the caller may read it, and only the run's own
	// scope, the author's project DEMO (goingScope), leaves it out of the search.
	scoped := model.Actor{Kind: "session", ID: "ses-scoped", Owner: new("alice"), Project: new("DEMO"), Proven: true,
		Credential: &model.Credential{Session: "ses-scoped", Projects: []string{"DEMO", "HIDDEN"}}}
	if keywords, err := rig.served.runGoingSearch(t.Context(), goingTestOrigin(), query, "", scoped.Recorded(), scoped, true); err != nil || len(keywords.Results) != 0 {
		t.Fatalf("the keyword leg alone found %+v, %v; want nothing, so every hit below is the meaning leg's", keywords.Results, err)
	}
	unscoped := model.BrowserActor("alice")
	if ids := goingSearchIDs(t, rig, unscoped, query); slices.Contains(ids, "OTHER-2") {
		t.Fatalf("the unscoped search found OTHER-2 among %v, so the crowd of %d does not fill the issue arm's %d candidates and this test proves nothing",
			ids, contracts.SearchKindDepth+1, contracts.SearchKindDepth)
	}
	if total := goingSearchTotal(t, rig, unscoped, query); total < contracts.SearchKindDepth {
		t.Fatalf("the unscoped search counted %d hits, fewer than the issue arm's %d the crowd fills, so the scoped count below proves nothing", total, contracts.SearchKindDepth)
	}
	if ids := goingSearchIDs(t, rig, scoped, query); !slices.Equal(ids, []string{"OTHER-2"}) {
		t.Errorf("the scoped search matched %v, want OTHER-2 alone: HIDDEN's issues, which the scope does not cover, took the issue arm's candidates", ids)
	}
	if total := goingSearchTotal(t, rig, scoped, query); total != 1 {
		t.Errorf("the scoped search counted %d hits, want 1, OTHER-2's: HIDDEN's issues, which the scope does not cover, are counted", total)
	}
}

// A scoped run's keyword search takes its candidates from the projects its author's scope covers
// alone (goingCoveredBM25Read) and counts only their matches (goingCoveredBM25Params), so a
// private project the author does not name can neither take them nor be counted:
// contracts.SearchKindDepth+1 issues of HIDDEN, one more than the bm25 read keeps of a kind in
// each of its lists and every one scored above OTHER-2, of a public project, leave OTHER-2 found
// and the one match counted. The control is the same search by an author scoped to no project,
// whose answer the crowd fills and whose count holds it, as the scoped search's would were its
// scope applied above the read alone.
func TestAScopedRunsKeywordSearchFindsAPublicIssuePastAHiddenCrowd(t *testing.T) {
	t.Parallel()
	const query = "quadrantix"
	rig := newBlockRig(t, testServerOptions{})
	seedActivityFixture(t, rig.database)
	rig.seedHiddenProject(t)
	rig.seed(t,
		fmt.Sprintf(`insert into issues (key, project_key, number, title, status, created_by, rank)
			select 'HIDDEN-' || n, 'HIDDEN', n, 'Quadrantix', 'todo', '{"kind":"system","id":"test"}', lpad(n::text, 4, '0')
			from generate_series(1, %d) n`, contracts.SearchKindDepth+1),
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('OTHER-2', 'OTHER', 2, 'A quadrantix of brass beside the sextant', 'todo', '{"kind":"system","id":"test"}', 'V')`,
	)

	unscoped := model.BrowserActor("alice")
	if ids := goingSearchIDs(t, rig, unscoped, query); slices.Contains(ids, "OTHER-2") {
		t.Fatalf("the unscoped search found OTHER-2 among %v, so the crowd of %d does not fill the read's %d candidates of a kind and this test proves nothing",
			ids, contracts.SearchKindDepth+1, contracts.SearchKindDepth)
	}
	if total := goingSearchTotal(t, rig, unscoped, query); total != contracts.SearchKindDepth+2 {
		t.Fatalf("the unscoped search counted %d matches, want %d, HIDDEN's crowd and OTHER-2, or the scoped count below proves nothing", total, contracts.SearchKindDepth+2)
	}
	// The author's credential lists HIDDEN too, so the caller may read it, and only the run's own
	// scope, the author's project DEMO (goingScope), leaves it out of the search.
	scoped := model.Actor{Kind: "session", ID: "ses-scoped", Owner: new("alice"), Project: new("DEMO"), Proven: true,
		Credential: &model.Credential{Session: "ses-scoped", Projects: []string{"DEMO", "HIDDEN"}}}
	if ids := goingSearchIDs(t, rig, scoped, query); !slices.Equal(ids, []string{"OTHER-2"}) {
		t.Errorf("the scoped search matched %v, want OTHER-2 alone: HIDDEN's issues, which the scope does not cover, took the bm25 read's candidates", ids)
	}
	if total := goingSearchTotal(t, rig, scoped, query); total != 1 {
		t.Errorf("the scoped search counted %d matches, want 1, OTHER-2's: HIDDEN's issues, which the scope does not cover, are counted", total)
	}
}

// seedHiddenProject adds HIDDEN, a private project of alice's that an author scoped to DEMO does
// not cover, and makes DEMO private and alice's too, so the scope's own project is private as
// well: the seed each scoped-run test of this file takes after seedActivityFixture.
func (rig blockRig) seedHiddenProject(t *testing.T) {
	t.Helper()
	rig.seed(t,
		`insert into projects (key, name, default_assignee) values ('HIDDEN', 'Hidden', 'alice')`,
		`update projects set visibility = 'private', owner = 'alice' where key in ('DEMO', 'HIDDEN')`)
}

// The roster read names every session that holds a claim: a session the listener lists no
// more whose claim stands is listed after the listener's, gone, with the issue it holds and since
// when, and no last_seen; a listed session that holds a claim carries it; and one that holds none
// is the row GET /api/v1/agents answers, while that route's own answer names neither
// the claims nor the gone session. The claim query binds the issue kind's visibility predicate
// (refs.VisibleKind), which hides only a node reserved for its author, and the store takes no
// such node of an issue (graphstore.VisibilityNotAdmittedError), so every claim on an open issue
// is one the run's person may read and is listed. The bar agent's read_roster, which reads
// that route (goingRosterTold), and the answer run's read (readRoster), list the same, and each
// counts the gone session in its total.
func TestTheRosterReadNamesEverySessionThatHoldsAClaim(t *testing.T) {
	t.Parallel()
	listener := newStatusListener(t, func(_ int, w http.ResponseWriter) { _, _ = w.Write([]byte(statusSessions)) })
	rig := newGoingAgentRigOver(t, newGoingWritesRigOn(t, listener.url, func(database *store.Store) *store.Store { return database }), nil)
	loop := newGoingLoop(t, rig)
	issue := func(title string) string {
		return decodeBody[model.Issue](t, rig.fixture(t, "alice", http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "DEMO", "title": title, "force": true,
		})).Key
	}
	held, abandoned := issue("Held by the planner"), issue("Held by a session that is gone")
	heldAt, abandonedAt := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC), time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	for key, claim := range map[string]struct {
		session string
		at      time.Time
	}{held: {"ses-a", heldAt}, abandoned: {"ses-gone", abandonedAt}} {
		if _, err := rig.database.Pool.Exec(context.Background(),
			`update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = $3 where key = $1`,
			key, claim.session, claim.at); err != nil {
			t.Fatalf("claim %s for %s: %v", key, claim.session, err)
		}
	}
	wantClaims := map[string][]goingRosterClaim{
		"ses-a":    {{Issue: held, At: timestampValue(heldAt)}},
		"ses-gone": {{Issue: abandoned, At: timestampValue(abandonedAt)}},
	}
	listed := decodeBody[[]map[string]any](t, dispatchRequest(t, rig.mux, http.MethodGet, "/api/v1/agents?limit=50", nil, "alice"))
	if len(listed) != 2 || slices.ContainsFunc(listed, func(row map[string]any) bool { _, claims := row["claims"]; return claims }) {
		t.Fatalf("GET /api/v1/agents answered %v, want the listener's two sessions as before, with no claims", listed)
	}

	t.Run("the answer run's read", func(t *testing.T) {
		reads := rig.served.goingRunReads(goingRequest{Author: model.Actor{Kind: "user", ID: "alice"}}, goingRunStart{reads: []string{going.ReadRoster}})
		read, err := reads.funcs[going.ReadRoster](t.Context(), json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		sessions := read.Tables[going.TableSessions]
		var ids []string
		for _, row := range sessions {
			id, _ := row[going.FieldSessionID].(string)
			ids = append(ids, id)
			claims, carries := row["claims"]
			if want, holds := wantClaims[id]; holds != carries || (holds && !reflect.DeepEqual(claims, want)) {
				t.Errorf("the row of %s carries the claims %v (%t), want %v", id, claims, carries, want)
			}
		}
		if !slices.Equal(ids, []string{"ses-a", "ses-b", "ses-gone"}) || sessions[2][going.FieldState] != "gone" || sessions[0][going.FieldState] != "live" {
			t.Errorf("the roster read lists %v, want the listener's two sessions, then ses-gone, gone", sessions)
		}
		if totals := read.Tables["totals"]; len(totals) != 1 || totals[0]["sessions"] != 3 || totals[0]["live"] != 2 || totals[0]["gone"] != 1 {
			t.Errorf("the roster read's totals %v, want 3 sessions, 2 live and 1 gone", totals)
		}
	})

	t.Run("the bar agent's read", func(t *testing.T) {
		// The total counts every session: the listener's two sessions and ses-gone.
		roster := goingAgentRosterRead(t, rig, loop, "which agents are working now and on what", 3, 3)
		told := roster.Sessions
		if roster.Total != 3 || len(told) != 3 {
			t.Fatalf("the model was told a total of %d and %v, want 3: the listener's two sessions, then ses-gone", roster.Total, told)
		}
		for index, row := range listed {
			id, _ := row[going.FieldSessionID].(string)
			got := maps.Clone(told[index])
			claims, carries := got["claims"]
			delete(got, "claims")
			if !reflect.DeepEqual(got, row) {
				t.Errorf("the model was told %v of %s, want the row GET /api/v1/agents answers, %v", told[index], id, row)
			}
			if want, holds := wantClaims[id]; holds != carries || (holds && fmt.Sprint(claims) != fmt.Sprintf("[map[at:%s issue:%s]]", want[0].At, want[0].Issue)) {
				t.Errorf("the row of %s carries the claims %v (%t), want %v", id, claims, carries, want)
			}
		}
		gone := told[2]
		_, seen := gone["last_seen"]
		if gone[going.FieldSessionID] != "ses-gone" || gone[going.FieldState] != "gone" || seen ||
			fmt.Sprint(gone["claims"]) != fmt.Sprintf("[map[at:%s issue:%s]]", timestampValue(abandonedAt), abandoned) {
			t.Errorf("the model was told %v last, want ses-gone, gone, with no last_seen and its claim of %s", gone, abandoned)
		}
	})
}

// TestTheRosterKeepsItsGoneSessionsFirstWithinItsBound: a roster longer than its bound keeps every
// gone session, up to the bound, before the sessions the listener lists, each part in its order.
func TestTheRosterKeepsItsGoneSessionsFirstWithinItsBound(t *testing.T) {
	t.Parallel()
	rows := make([]goingRosterRow, 5)
	for index, id := range []string{"live-1", "live-2", "live-3", "gone-1", "gone-2"} {
		rows[index].SessionID = id
	}
	for _, c := range []struct {
		most int
		want []string
	}{
		{most: 5, want: []string{"live-1", "live-2", "live-3", "gone-1", "gone-2"}},
		{most: 4, want: []string{"live-1", "live-2", "gone-1", "gone-2"}},
		{most: 2, want: []string{"gone-1", "gone-2"}},
		{most: 1, want: []string{"gone-1"}},
	} {
		var got []string
		for _, row := range goingRosterCut(rows, 2, c.most) {
			got = append(got, row.SessionID)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("the roster cut to %d keeps %v, want %v", c.most, got, c.want)
		}
	}
}
