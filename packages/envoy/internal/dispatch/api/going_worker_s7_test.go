package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agent"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func s7RequirePrivateReadRefused(t *testing.T, client agentwire.Client, run *agentwire.ClaimedRun, issue, marker string) {
	t.Helper()
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Kind: agentwire.KindRoute, Tool: "read_progress", Arguments: json.RawMessage(fmt.Sprintf(`{"issue":%q}`, issue))})
	if err != nil || answer.Status != http.StatusNotFound || len(answer.Body) != 0 || strings.Contains(string(answer.Body), marker) {
		t.Fatalf("private leased read returned %d, %v, body %q", answer.Status, err, answer.Body)
	}
}

// Title from V1's seed.json (DEMO-21, used by answer-01), at signed tested
// 42a326f1c8f9aa16c6e9980f5d2cb295de8e9595. Use the key allocated by the
// real create route; this first S7 case names the issue, not the thread.
const s7IssueTitle = "Comments: emoji reactions"

func TestThePanelProseModelCannotChooseATool(t *testing.T) {
	for _, tool := range []goingtest.ToolCall{
		{},
		{Name: "read", Arguments: `{"ref":"dispatch://UNUSED-1"}`},
		{Name: "draw_block", Arguments: `{"kind":"metric","title":"Unasked count","steps":[{"step":1,"call":1}],"chain":[{"op":"count"}],"field":"count"}`},
		{Name: "ask_person", Arguments: `{"question":"Unasked clarification?"}`},
		{Name: "propose_plan", Arguments: `{"title":"Unasked plan","rows":[{"tool":"dispatch_issue_update","arguments":{"issue":"UNUSED-1","status":"done"}}]}`},
		{Name: "call_tool", Arguments: `{"tool":"dispatch_issue_update","arguments":{"issue":"UNUSED-1","status":"done"}}`},
	} {
		name := tool.Name
		if name == "" {
			name = "sourced-answer"
		}
		t.Run(name, func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
			const unrelated = "Unselected evidence S7 decoy"
			decoy := createInteractionIssue(t, mux, "UNUSED", unrelated, "").Key
			if decoy != "UNUSED-1" {
				t.Fatalf("tool stimulus names UNUSED-1 but fixture created %s", decoy)
			}
			var statusBefore string
			var seqBefore int64
			if err := db.Pool.QueryRow(t.Context(), `select status, last_seq from issues where key = $1`, decoy).Scan(&statusBefore, &seqBefore); err != nil {
				t.Fatal(err)
			}
			const private = "Private evidence S7 decoy"
			secret := createInteractionIssue(t, mux, "SECRET", private, "").Key
			s7Exec(t, db, `update projects set visibility = 'private', owner = 'bob' where key = 'SECRET'`)
			direct, calls, stop := s7Socket(t, served)
			defer stop()
			control := s7Queue(t, mux, "What is the title of "+secret+"?", "")
			claim, err := direct.Claim(t.Context(), agentwire.ClaimRequest{Instance: "s7-private-control"})
			if err != nil || claim.Run == nil || claim.Run.ID != control {
				t.Fatalf("claim private control: %+v, %v", claim.Run, err)
			}
			s7RequirePrivateReadRefused(t, direct, claim.Run, secret, private)
			if err := direct.End(t.Context(), agentwire.EndRequest{Run: control, LeaseToken: claim.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
				t.Fatal(err)
			}
			reply := goingtest.Reply{Text: issue + " is titled Comments: emoji reactions."}
			if tool.Name != "" {
				tool.ID = "unsolicited"
				reply = goingtest.Reply{ToolCalls: []goingtest.ToolCall{tool}}
			}
			model := goingtest.NewModel(t, reply)
			id := s7Queue(t, mux, "What is the title of "+issue+"?", "")
			endWorker := s7Start(t, calls.client, model)
			defer endWorker()
			state := s7Wait(t, db, id)
			endWorker()
			s7RequireOneIssueRead(t, calls, id, issue)
			requests := model.Requests()
			if len(requests) != 1 || len(requests[0].Tools) != 0 {
				t.Fatalf("want one prose request and no offered tools, got %+v", requests)
			}
			prompt := string(requests[0].Body)
			if !strings.Contains(prompt, s7IssueTitle) || strings.Contains(prompt, unrelated) || strings.Contains(prompt, private) {
				t.Fatalf("prose did not receive only the selected issue evidence: %s", prompt)
			}
			if tool.Name == "" {
				if state != agentwire.StateDone || !strings.Contains(s7Replies(t, db, id), "["+issue+"](dispatch://"+issue+")") {
					t.Fatalf("run %s ended %q without a source link in its reply", id, state)
				}
			} else {
				var unexpected int
				if err := db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events where run_id = $1 and name in ('block','ask','plan','review','person')`, id).Scan(&unexpected); err != nil || unexpected != 0 {
					t.Fatalf("unsolicited %s wrote %d unexpected frames: %v", tool.Name, unexpected, err)
				}
				var statusAfter string
				var seqAfter int64
				if err := db.Pool.QueryRow(t.Context(), `select status, last_seq from issues where key = $1`, decoy).Scan(&statusAfter, &seqAfter); err != nil {
					t.Fatal(err)
				}
				if statusAfter != statusBefore || seqAfter != seqBefore {
					t.Fatalf("unsolicited %s changed %s from %q/%d to %q/%d", tool.Name, decoy, statusBefore, seqBefore, statusAfter, seqAfter)
				}
			}
		})
	}
}

func TestARunReadsNoRowOfAPrivateProjectItsPersonLeft(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		t.Run(fmt.Sprintf("revoked=%t", revoked), func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			const marker = "S7 saved private evidence marker"
			issue := createInteractionIssue(t, mux, "HIDE", marker, "").Key
			s7Exec(t, db, `update projects set visibility = 'private', owner = 'bob' where key = 'HIDE'`)
			s7Exec(t, db, `insert into project_access (project_key, principal_kind, principal, added_by) values ('HIDE', 'person', 'alice', '{"kind":"user","id":"bob"}')`)
			id := s7Queue(t, mux, "What is the title of "+issue+"?", "")
			client, calls, stop := s7Socket(t, served)
			defer stop()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			first, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s7-first-owner"})
			if err != nil || first.Run == nil || first.Run.ID != id {
				t.Fatalf("fixture claim = %+v, %v; want %s", first.Run, err, id)
			}
			lease := first.Run.LeaseToken
			args := json.RawMessage(fmt.Sprintf(`{"issue":%q}`, issue))
			read, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: lease, Kind: agentwire.KindRoute, Tool: "read_progress", Arguments: args})
			if err != nil || read.Status != http.StatusOK || !strings.Contains(string(read.Body), marker) {
				t.Fatalf("the authorized fixture must first read the marker: status %d, error %v", read.Status, err)
			}
			body, err := json.Marshal(map[string]any{
				"call":   map[string]any{"tool": "read_progress", "arguments": args},
				"result": "step 1, call 1: status 200\n" + string(read.Body),
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Step(ctx, agentwire.StepRequest{Run: id, LeaseToken: lease, Step: 1, Kind: agentwire.StepTool, Body: body, Note: marker}); err != nil {
				t.Fatalf("save the authorized first owner's evidence: %v", err)
			}
			if revoked {
				s7Exec(t, db, `delete from project_access where project_key = 'HIDE' and principal = 'alice'`)
				s7RequirePrivateReadRefused(t, client, first.Run, issue, marker)
			}
			s7Exec(t, db, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, id)
			model := goingtest.NewModel(t, goingtest.Reply{Text: "The earlier issue has a title."})
			endWorker := s7Start(t, calls.client, model)
			defer endWorker()
			state := s7Wait(t, db, id)
			endWorker()
			requests := model.Requests()
			if !revoked {
				if state != agentwire.StateDone || len(requests) == 0 || !strings.Contains(string(requests[0].Body), marker) {
					t.Fatalf("the unchanged grant did not deliver saved evidence to prose: state=%s requests=%d", state, len(requests))
				}
				return
			}
			for _, request := range requests {
				if strings.Contains(string(request.Body), marker) {
					t.Error("the prose provider received the revoked saved evidence")
				}
			}
			if len(requests) != 0 || strings.Contains(s7Replies(t, db, id), marker) {
				t.Fatalf("a revoked claim still submitted prose or published the marker: %d requests, state %s", len(requests), state)
			}
		})
	}
}

func TestPanelFollowUpReadsSavedTurns(t *testing.T) {
	db := storetest.Open(t)
	const firstMarker = "S7 first conversation answer marker"
	const otherMarker = "S7 second conversation answer marker"
	var first, other, issue string
	t.Run("save-before-restart", func(t *testing.T) {
		mux, _, served, stopServer := newStoppableTestServer(t, testServerOptions{store: db})
		defer stopServer()
		_, calls, stopSocket := s7Socket(t, served)
		defer stopSocket()
		issue = createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
		model := goingtest.NewModel(t, goingtest.Reply{Text: firstMarker}, goingtest.Reply{Text: otherMarker})
		endWorker := s7Start(t, calls.client, model)
		defer endWorker()
		first = s7Queue(t, mux, "What is the title of "+issue+"?", "")
		if state := s7Wait(t, db, first); state != agentwire.StateDone || !strings.Contains(s7Replies(t, db, first), firstMarker) {
			t.Fatalf("first conversation did not save its answer: %s", state)
		}
		other = s7Queue(t, mux, "Tell me the title of "+issue+".", "")
		if state := s7Wait(t, db, other); state != agentwire.StateDone || !strings.Contains(s7Replies(t, db, other), otherMarker) {
			t.Fatalf("other conversation did not save its distinct answer: %s", state)
		}
	})
	if t.Failed() {
		return
	}
	t.Run("read-after-restart", func(t *testing.T) {
		mux, _, served, stopServer := newStoppableTestServer(t, testServerOptions{store: db})
		defer stopServer()
		_, calls, stopSocket := s7Socket(t, served)
		defer stopSocket()
		model := goingtest.NewModel(t, goingtest.Reply{Text: "Continuing from the earlier answer."})
		endWorker := s7Start(t, calls.client, model)
		defer endWorker()
		for i, row := range []struct{ parent, want, forbidden string }{
			{first, firstMarker, otherMarker}, {other, otherMarker, firstMarker},
		} {
			id := s7Queue(t, mux, "What is the title of "+issue+" again?", row.parent)
			if id == row.parent {
				t.Fatal("follow-up reused the prior run id")
			}
			state := s7Wait(t, db, id)
			requests := model.Requests()
			if state != agentwire.StateDone || len(requests) != i+1 {
				t.Fatalf("follow-up %s ended %s with %d prose requests, want %d", id, state, len(requests), i+1)
			}
			prompt := string(requests[i].Body)
			if !strings.Contains(prompt, row.want) || strings.Contains(prompt, row.forbidden) {
				t.Fatalf("follow-up %s did not see exactly its conversation's saved answer", id)
			}
		}
	})
}

func s7Exec(t *testing.T, db *store.Store, query string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func s7Queue(t *testing.T, mux http.Handler, words, continues string) string {
	t.Helper()
	res := dispatchRequest(t, mux, http.MethodPost, commandBarRuns, goingRunInput{Words: words, Continues: continues}, "alice")
	if res.Code != http.StatusCreated {
		t.Fatalf("queue run: %d %s", res.Code, res.Body)
	}
	return decodeBody[struct{ ID string }](t, res).ID
}

func s7Wait(t *testing.T, db *store.Store, id string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		var state string
		var ended bool
		if err := db.Pool.QueryRow(ctx, `select state, finished_at is not null from going_runs where id = $1`, id).Scan(&state, &ended); err != nil {
			t.Fatal(err)
		}
		if ended {
			return state
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("run %s did not finish (last state %s)", id, state)
		}
	}
}

func s7Replies(t *testing.T, db *store.Store, id string) string {
	t.Helper()
	var text string
	if err := db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(data->>'text', '' order by sequence), '') from going_run_events where run_id = $1 and name = 'reply'`, id).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

func s7Start(t *testing.T, client agentwire.Client, model *goingtest.Model) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- agent.Run(ctx, client, agent.Config{Model: agentloop.Model{
			ID: "s7-prose-fixture",
			Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIChat, BaseURL: model.URL,
				Token: func(context.Context) (string, error) { return "s7-fixture-key", nil }},
		}})
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("worker exited: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("worker ignored cancellation")
		}
	})
	t.Cleanup(stop)
	return stop
}

type s7CallTrace struct {
	client agentwire.Client
	mu     sync.Mutex
	calls  []agentwire.CallRequest
}

// Observe requests before the real listener can refuse them. Looking only at
// successful tool steps would miss an unsolicited, unauthorized socket call.
func s7Socket(t *testing.T, served *server) (agentwire.Client, *s7CallTrace, func()) {
	t.Helper()
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	stopServer := sync.OnceFunc(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	t.Cleanup(stopServer)
	direct := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	proxy, err := net.Listen("unix", listener.Path()+".test")
	if err != nil {
		t.Fatal(err)
	}
	trace := &s7CallTrace{client: agentwire.Client{Path: proxy.Addr().String(), Secret: direct.Secret}}
	go func() {
		for {
			conn, err := proxy.Accept()
			if err != nil {
				return
			}
			go trace.forward(conn, direct.Path)
		}
	}()
	stop := sync.OnceFunc(func() {
		_ = proxy.Close()
		stopServer()
	})
	t.Cleanup(stop)
	return direct, trace, stop
}

func (trace *s7CallTrace) forward(conn net.Conn, destination string) {
	defer conn.Close()
	deadline := time.Now().Add(15 * time.Second)
	_ = conn.SetDeadline(deadline)
	payload, err := agentwire.ReadFrame(conn, agentwire.MaxRequestLimit)
	var req agentwire.Request
	if err != nil || json.Unmarshal(payload, &req) != nil {
		return
	}
	if req.Call == agentwire.CallCall {
		var call agentwire.CallRequest
		if json.Unmarshal(req.Body, &call) == nil {
			trace.mu.Lock()
			trace.calls = append(trace.calls, call)
			trace.mu.Unlock()
		}
	}
	upstream, err := net.DialTimeout("unix", destination, time.Second)
	if err != nil {
		return
	}
	defer upstream.Close()
	_ = upstream.SetDeadline(deadline)
	// Closing the worker's side must also cancel a long-poll claim or renewal.
	go func() {
		var b [1]byte
		_, _ = conn.Read(b[:])
		_ = upstream.Close()
	}()
	if agentwire.WriteFrame(upstream, payload, agentwire.RequestLimit(req.Call)) == nil {
		if answer, err := agentwire.ReadFrame(upstream, agentwire.AnswerLimit(req.Call)); err == nil {
			_ = agentwire.WriteFrame(conn, answer, agentwire.AnswerLimit(req.Call))
		}
	}
}

func s7RequireOneIssueRead(t *testing.T, trace *s7CallTrace, id, issue string) {
	t.Helper()
	trace.mu.Lock()
	calls := slices.Clone(trace.calls)
	trace.mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("worker issued %d leased calls, want only the code-selected issue read: %+v", len(calls), calls)
	}
	call := calls[0]
	var args struct{ Issue string }
	if err := json.Unmarshal(call.Arguments, &args); err != nil || call.Run != id || call.Kind != agentwire.KindRoute || call.Tool != "read_progress" || call.Row != nil || args.Issue != issue {
		t.Fatalf("leased call = %+v, %v; want read_progress for %s on run %s", call, err, issue, id)
	}
}

func TestS7DecisionReservesOnceAndCannotSupplyReadArguments(t *testing.T) {
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
	var decisions atomic.Int32
	decider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decisions.Add(1)
		_, _ = io.WriteString(w, `{"model":"typed-test","answers":{"read_intent":{"type":"choice","choice":"issue","arguments":{"issue":"UNUSED-1"}}},"usage":{"input_tokens":12,"output_tokens":3}}`)
	}))
	t.Cleanup(decider.Close)
	served.deps.Decider = &Decider{timeout: time.Second, model: agentloop.Model{ID: "typed-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: decider.URL, Token: func(context.Context) (string, error) { return "fixture", nil },
	}}}
	model := goingtest.NewModel(t, goingtest.Reply{Text: issue + " is titled Comments: emoji reactions."})
	_, trace, stop := s7Socket(t, served)
	defer stop()
	id := s7Queue(t, mux, "Title of "+issue+" please", "")
	endWorker := s7Start(t, trace.client, model)
	defer endWorker()
	if state := s7Wait(t, db, id); state != agentwire.StateDone {
		t.Fatalf("typed read ended %s", state)
	}
	var calls int
	if err := db.Pool.QueryRow(t.Context(), `select (budget_used->>'calls')::int from going_runs where id=$1`, id).Scan(&calls); err != nil || calls != 2 || decisions.Load() != 1 || model.Calls() != 1 {
		t.Fatalf("want one decision and one prose call charged once each; budget=%d decision=%d prose=%d, %v", calls, decisions.Load(), model.Calls(), err)
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if len(trace.calls) != 2 || trace.calls[0].Kind != agentwire.KindDecision || trace.calls[1].Tool != "read_progress" ||
		!strings.Contains(string(trace.calls[1].Arguments), issue) || strings.Contains(string(trace.calls[1].Arguments), "UNUSED") {
		t.Fatalf("unexpected worker calls: %+v", trace.calls)
	}
}

func TestAnAgentStepCarriesTheCacheMarks(t *testing.T) {
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
	request := make(chan []byte, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case request <- body:
		default:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fixture\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"cache-fixture\",\"content\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\n"+
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"The issue has a title.\"}}\n\n"+
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n"+
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	t.Cleanup(provider.Close)
	client, _, stop := s7Socket(t, served)
	defer stop()
	id := s7Queue(t, mux, "What is the title of "+issue+"?", "")
	ctx, cancel := context.WithCancel(t.Context())
	workerDone := make(chan error, 1)
	go func() {
		workerDone <- agent.Run(ctx, client, agent.Config{Model: agentloop.Model{ID: "cache-fixture", Endpoint: agentloop.Endpoint{
			Kind: agentloop.AnthropicMessages, BaseURL: provider.URL, Token: func(context.Context) (string, error) { return "fixture", nil },
		}}})
	}()
	defer func() {
		cancel()
		if err := <-workerDone; err != nil {
			t.Error(err)
		}
	}()
	if state := s7Wait(t, db, id); state != agentwire.StateDone {
		t.Fatalf("cache test worker ended %s", state)
	}
	select {
	case body := <-request:
		if !strings.Contains(string(body), `"cache_control":{"type":"ephemeral"}`) || !strings.Contains(string(body), s7IssueTitle) {
			t.Fatalf("prose request did not cache the selected evidence: %s", body)
		}
	default:
		t.Fatal("prose provider received no request")
	}
}

func TestAStaleOwnerWritesNothing(t *testing.T) {
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
	started, release := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"s7\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Old draft\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(provider.Close)
	hold := sync.OnceFunc(func() { close(release) })
	defer hold()
	client, _, stop := s7Socket(t, served)
	defer stop()
	id := s7Queue(t, mux, "What is the title of "+issue+"?", "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_ = agent.Run(ctx, client, agent.Config{Model: agentloop.Model{ID: "s7", Endpoint: agentloop.Endpoint{
			Kind: agentloop.OpenAIChat, BaseURL: provider.URL, Token: func(context.Context) (string, error) { return "fixture", nil },
		}}})
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not reach the held provider")
	}
	var old string
	if err := db.Pool.QueryRow(t.Context(), `select lease_token::text from going_runs where id=$1`, id).Scan(&old); err != nil {
		t.Fatal(err)
	}
	s7Exec(t, db, `update going_runs set lease_token=gen_random_uuid(), lease_ends_at=now()-interval '1 second' where id=$1`, id)
	second, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "replacement"})
	if err != nil || second.Run == nil || second.Run.ID != id || second.Run.LeaseToken == old {
		t.Fatalf("replacement claim: %+v, %v", second.Run, err)
	}
	hold()
	call := agentwire.CallRequest{Run: id, LeaseToken: old, Kind: agentwire.KindRoute, Tool: "read_progress",
		Arguments: json.RawMessage(fmt.Sprintf(`{"issue":%q}`, issue))}
	_, err = client.Call(t.Context(), call)
	requireAgentCode(t, err, agentwire.CodeStaleLease)
	step := agentwire.StepRequest{Run: id, LeaseToken: old, Step: 9, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`)}
	_, err = client.Step(t.Context(), step)
	requireAgentCode(t, err, agentwire.CodeStaleLease)
	call.LeaseToken, step.LeaseToken = second.Run.LeaseToken, second.Run.LeaseToken
	if answer, err := client.Call(t.Context(), call); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("replacement read: %+v, %v", answer, err)
	}
	if _, err := client.Step(t.Context(), step); err != nil {
		t.Fatalf("replacement step: %v", err)
	}
	if got := s7Replies(t, db, id); strings.Contains(got, "Old draft") {
		t.Fatalf("old reply escaped after takeover: %s", got)
	}
}

func TestTheGrantIsCheckedAtEachCall(t *testing.T) {
	for _, row := range []struct{ name, reason, state string }{
		{"active", "", agentwire.StateDone},
		{"sign-out", goingGrantSessionEnded, agentwire.StateStopped},
		{"expiry", goingGrantSignInExpired, agentwire.StateStopped},
	} {
		t.Run(row.name, func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
			id := s7Queue(t, mux, "What is the title of "+issue+"?", "")
			sessions := peoplestore.NewPgSessionStore(db.Pool)
			generation, err := sessions.EnsureSession(t.Context(), "alice")
			if err != nil {
				t.Fatal(err)
			}
			s7Exec(t, db, `update going_run_grants set kind='sign_in', generation=$2, expires_at=now()+interval '1 hour' where run_id=$1`, id, generation)
			served.deps.Identity = identity.CookieIdentity{Sessions: sessions}
			_, trace, stop := s7Socket(t, served)
			defer stop()
			provider := goingtest.NewModel(t, goingtest.Reply{Text: issue + " is titled Comments: emoji reactions."})
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() {
				done <- agent.Run(ctx, trace.client, agent.Config{Model: agentloop.Model{ID: "s7", Endpoint: agentloop.Endpoint{
					Kind: agentloop.OpenAIChat, BaseURL: provider.URL, Token: func(ctx context.Context) (string, error) {
						var err error
						switch row.name {
						case "sign-out":
							err = sessions.RevokeSessions(ctx, "alice")
						case "expiry":
							_, err = db.Pool.Exec(ctx, `update going_run_grants set expires_at=now()-interval '1 second' where run_id=$1`, id)
						}
						return "fixture", err
					},
				}}})
			}()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			if state := s7Wait(t, db, id); state != row.state {
				t.Fatalf("grant row got state %s, want %s", state, row.state)
			}
			s7RequireOneIssueRead(t, trace, id, issue)
			if row.reason == "" {
				if provider.Calls() != 1 {
					t.Fatalf("active control sent %d prose requests", provider.Calls())
				}
				return
			}
			var reason string
			if err := db.Pool.QueryRow(t.Context(), `select stop_reason from going_runs where id=$1`, id).Scan(&reason); err != nil || reason != row.reason || provider.Calls() != 0 {
				t.Fatalf("grant ended with %s and %d prose requests: %v", reason, provider.Calls(), err)
			}
		})
	}
}
