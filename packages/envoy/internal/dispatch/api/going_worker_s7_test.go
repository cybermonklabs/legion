package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Bind this in a test file to the production going/agent.Run when S7 ports it.
// S6 has only the server side of agent/v1. Do not bind this to a scripted client.
var runS7PanelWorker func(context.Context, agentwire.Client, agentloop.Model) error

func requireS7PanelWorker(t *testing.T) {
	t.Helper()
	if runS7PanelWorker == nil {
		t.Fatal("S7_WORKER_UNBOUND: pinned S6 has no production going/agent.Run to bind to this leased fixture")
	}
}

// Title from V1's seed.json (DEMO-21, used by answer-01), at signed tested
// 42a326f1c8f9aa16c6e9980f5d2cb295de8e9595. Use the key allocated by the
// real create route; this first S7 case names the issue, not the thread.
const s7IssueTitle = "Comments: emoji reactions"

func TestThePanelProseModelCannotChooseATool(t *testing.T) {
	requireS7PanelWorker(t)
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
			const private = "Private evidence S7 decoy"
			secret := createInteractionIssue(t, mux, "SECRET", private, "").Key
			s7Exec(t, db, `update projects set visibility = 'private', owner = 'bob' where key = 'SECRET'`)
			if res := dispatchRequest(t, mux, http.MethodGet, "/api/v2/issues/"+secret, nil, "alice"); res.Code == http.StatusOK || strings.Contains(res.Body.String(), private) {
				t.Fatalf("the private control is visible to Alice: %d", res.Code)
			}
			reply := goingtest.Reply{Text: issue + " is titled Comments: emoji reactions."}
			if tool.Name != "" {
				tool.ID = "unsolicited"
				reply = goingtest.Reply{ToolCalls: []goingtest.ToolCall{tool}}
			}
			model := goingtest.NewModel(t, reply)
			id := s7Queue(t, mux, "What is the title of "+issue+"?", "")
			_, calls, stop := s7Socket(t, served)
			defer stop()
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
				var issueState string
				if err := db.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, decoy).Scan(&issueState); err != nil || issueState != "backlog" {
					t.Fatalf("unsolicited %s changed %s to %q: %v", tool.Name, decoy, issueState, err)
				}
			}
		})
	}
}

func TestARunReadsNoRowOfAPrivateProjectItsPersonLeft(t *testing.T) {
	requireS7PanelWorker(t)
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
				if res := dispatchRequest(t, mux, http.MethodGet, "/api/v2/issues/"+issue, nil, "alice"); res.Code == http.StatusOK || strings.Contains(res.Body.String(), marker) {
					t.Fatalf("privacy control failed: Alice can still read %s (%d)", issue, res.Code)
				}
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
	requireS7PanelWorker(t)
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
		done <- runS7PanelWorker(ctx, client, agentloop.Model{
			ID: "s7-prose-fixture",
			Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIChat, BaseURL: model.URL,
				Token: func(context.Context) (string, error) { return "s7-fixture-key", nil }},
		})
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
