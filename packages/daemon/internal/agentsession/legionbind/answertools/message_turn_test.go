package answertools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/answercall"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/websearch"
)

// The relay and the role owner of a harness of migrated Legion roles: Envoy's program beside the
// harness, and the Legion binding that owns the role sessions.
var (
	testRelay     = event.Service("envoy")
	testRoleOwner = event.Service("legion-harness")
)

const (
	dispatchSession = "ses_role"
	anthropicKey    = "anthropic-fixture-key"
	driverRefusal   = "A message is not a work assignment"
	claimRefusal    = "your claim's repository is acme/claim"
)

// toolsFixture is the three tools over stand-ins that record every request a call sends outside
// the driver: a GitHub world behind Cipher's real mint, a dispatch command, and Anthropic.
type toolsFixture struct {
	t              *testing.T
	world          *githubtest.World
	mint           *ghMint
	ghHost         ghtool.Host
	agent          ghtool.Agent
	dispatchHost   dispatchtool.Host
	dispatchRecord string
	sessionToken   string
	anthropic      *anthropicStandIn
	webHost        websearch.Host

	mu       sync.Mutex
	resolved map[string]int
	journals map[string]*syncJournal
}

func newToolsFixture(t *testing.T) *toolsFixture {
	t.Helper()
	world := githubtest.NewWorld(t, githubtest.WorldSpec{
		Apps: []githubtest.App{{Slug: "agent", Role: "implementer", ID: 101, Login: "agent[bot]", Owners: map[string]string{"acme": "write"}}},
		Repos: []githubtest.Repo{
			{Owner: "acme", Name: "claim", Private: true, DefaultBranch: "main", Issues: []int{1}, Pulls: []githubtest.Pull{{Number: 1, Head: strings.Repeat("a", 40)}},
				Files: map[string]map[string]string{"main": {"fact.txt": "claim evidence"}}},
			{Owner: "acme", Name: "sibling", Private: true, DefaultBranch: "main", Files: map[string]map[string]string{"main": {"fact.txt": "sibling evidence"}}},
		},
	})
	root := t.TempDir()
	guard := filepath.Join(root, "guard")
	writeFile(t, guard, "#!/bin/sh\nexit 0\n", 0o700)
	repo, err := ghrepo.Parse("claim", "acme/claim")
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	f := &toolsFixture{t: t, world: world, mint: newGHMint(t, world), resolved: map[string]int{}, journals: map[string]*syncJournal{}}
	gh := world.Gh(t, githubtest.GhShimBinary(t), realGH(t))
	f.ghHost = ghtool.Host{GH: gh, Legion: gh, StateDir: filepath.Join(root, "gh-state"), Log: logger, Now: time.Now, LeakCheck: fixedGuard(guard)}
	f.agent = ghtool.Agent{Issue: "EXAMPLE-1", Role: claim.Role("implementer"), Session: f.mint.rig.RuntimeID(), Phase: "implement", Repository: repo, Head: strings.Repeat("a", 40)}

	f.dispatchRecord = filepath.Join(root, "dispatch-record")
	dispatch := filepath.Join(root, "bin", "dispatch")
	writeFile(t, dispatch, "#!/bin/sh\n{\n  printf 'argv'\n  for a in \"$@\"; do printf ' %s' \"$a\"; done\n  printf '\\n'\n"+
		"  printf 'session %s\\n' \"$DISPATCH_SESSION_ID\"\n  printf 'token_file %s\\n' \"$DISPATCH_TOKEN_FILE\"\n"+
		"  printf 'token %s\\n' \"${DISPATCH_TOKEN:-none}\"\n} >> '"+f.dispatchRecord+"'\nprintf 'INFRA-1: the fixture issue\\n'\n", 0o700)
	f.sessionToken = filepath.Join(root, "session-dispatch-token")
	writeFile(t, f.sessionToken, "the-sessions-own-token\n", 0o600)
	personToken := filepath.Join(root, "person-dispatch-token")
	writeFile(t, personToken, "a-persons-token\n", 0o600)
	bun := filepath.Join(root, "bun")
	if err := os.MkdirAll(bun, 0o700); err != nil {
		t.Fatal(err)
	}
	f.dispatchHost = dispatchtool.Host{
		Dispatch: dispatch, BunDir: bun, URL: "https://dispatch.example", TokenFile: personToken, StateDir: filepath.Join(root, "dispatch-state"),
		Bounds: config.AnswerBounds{GHCall: 15 * time.Second, GHOutputChars: 8000, GHCalls: 20}, Log: logger, Now: time.Now,
	}

	f.anthropic = newAnthropicStandIn(t)
	keyFile := filepath.Join(root, "anthropic-key")
	writeFile(t, keyFile, anthropicKey+"\n", 0o600)
	f.webHost = websearch.Host{
		Endpoint: config.AnswerEndpoint{BaseURL: f.anthropic.srv.URL, Credential: config.AnswerCredential{File: keyFile}},
		Model:    "claude-standin", PricePerSearch: 0.01, Bounds: config.AnswerBounds{OutputTokens: 1000, GHOutputChars: 8000},
		Log: logger, Now: time.Now,
	}
	return f
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// next numbers the next call of tool in its own journal, as the binding numbers a session's calls.
func (f *toolsFixture) next(tool string) (int, *syncJournal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved[tool]++
	journal := f.journals[tool]
	if journal == nil {
		journal = &syncJournal{rows: map[int]answercall.Call{}}
		f.journals[tool] = journal
	}
	return f.resolved[tool], journal
}

func (f *toolsFixture) resolvedCount(tool string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resolved[tool]
}

// tools are the three tools as the binding wires them. The gh resolver gives write authority, so a
// refused write shows that a message turn refuses it whatever the binding says.
func (f *toolsFixture) tools() []tools.Tool {
	return []tools.Tool{
		NewGH(GHDeps{Host: f.ghHost, Credentials: f.mint, Resolve: func(_ context.Context, in tools.Invocation) (GHCall, error) {
			seq, journal := f.next(answercall.GH)
			return GHCall{Agent: f.agent, AnswerID: "turn-gh", Seq: seq, N: seq, Calls: journal, WriteAssigned: true,
				Bounds: ghtool.Bounds{GHCall: 15 * time.Second, GHOutputChars: 8000, GHCalls: 20}}, nil
		}}),
		NewDispatch(DispatchDeps{Host: f.dispatchHost, Resolve: func(_ context.Context, in tools.Invocation) (DispatchCall, error) {
			seq, journal := f.next(answercall.Dispatch)
			return DispatchCall{Session: dispatchSession, TokenFile: f.sessionToken, AnswerID: "turn-dispatch", Seq: seq, N: seq, Calls: journal}, nil
		}}),
		NewWebSearch(WebSearchDeps{Host: f.webHost, Resolve: func(_ context.Context, in tools.Invocation) (WebSearchCall, error) {
			seq, journal := f.next(answercall.WebSearch)
			return WebSearchCall{AnswerID: "turn-web", Seq: seq, N: seq, Calls: journal}, nil
		}}),
	}
}

// dispatchRuns are the dispatch command's runs, each the lines it recorded.
func (f *toolsFixture) dispatchRuns() [][]string {
	f.t.Helper()
	data, err := os.ReadFile(f.dispatchRecord)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	var runs [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.HasPrefix(line, "argv") {
			runs = append(runs, nil)
		}
		if len(runs) > 0 {
			runs[len(runs)-1] = append(runs[len(runs)-1], line)
		}
	}
	return runs
}

// syncJournal is a call journal the driver's loop writes while a test reads it.
type syncJournal struct {
	mu   sync.Mutex
	rows map[int]answercall.Call
}

func (j *syncJournal) StartAnswerToolCall(_ context.Context, call answercall.Call) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, exists := j.rows[call.Seq]; exists {
		return answercall.ErrRecorded
	}
	j.rows[call.Seq] = call
	return nil
}

func (j *syncJournal) FinishAnswerToolCall(_ context.Context, _ string, seq int, result string, exit *int, at time.Time) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	row := j.rows[seq]
	row.Result, row.Exit, row.FinishedAt = &result, exit, &at
	j.rows[seq] = row
	return nil
}

func (j *syncJournal) AnswerToolCall(_ context.Context, _ string, seq int) (answercall.Call, bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	row, exists := j.rows[seq]
	return row, exists, nil
}

// anthropicStandIn answers Anthropic's Messages route as a server-side web search does, and
// records each request.
type anthropicStandIn struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []string
	keys     []string
}

func newAnthropicStandIn(t *testing.T) *anthropicStandIn {
	a := &anthropicStandIn{}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		a.mu.Lock()
		a.requests = append(a.requests, req.Method+" "+req.URL.Path+" "+string(body))
		a.keys = append(a.keys, req.Header.Get("X-Api-Key"))
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"content":[`+
			`{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"fixture fact"}},`+
			`{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","url":"https://example.com/fact","title":"Fact"}]},`+
			`{"type":"text","text":"The fixture fact.","citations":[{"url":"https://example.com/fact"}]}],`+
			`"usage":{"input_tokens":10,"output_tokens":5}}`)
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *anthropicStandIn) seen() ([]string, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests), slices.Clone(a.keys)
}

// turnModel answers a turn's first request with its calls, and each later one with its last words.
type turnModel struct {
	calls []toolCall
}

type toolCall struct{ id, name, args string }

func (m *turnModel) call(_ context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
	if req.OutputTokens <= 0 || req.Time <= 0 {
		return agentloop.CallResult{}, errors.New("agentloop: the call has no output token or time bound")
	}
	for _, msg := range slices.Concat(req.History, req.Input) {
		for _, b := range msg.Blocks {
			if b.Kind == agentloop.ToolResultBlock {
				return agentloop.CallResult{Step: agentloop.Step{Model: req.Model.ID, Finish: "stop",
					Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "done"}}}}, nil
			}
		}
	}
	var blocks []agentloop.Block
	for _, c := range m.calls {
		blocks = append(blocks, agentloop.Block{Kind: agentloop.ToolCallBlock, ToolCallID: c.id, Name: c.name, Input: json.RawMessage(c.args)})
	}
	return agentloop.CallResult{Step: agentloop.Step{Model: req.Model.ID, Blocks: blocks, Finish: "tool-calls"}}, nil
}

// harness is a driver of role sessions with message turns, over a session log of its own.
type harness struct {
	t   *testing.T
	log *sessionlog.PG
}

func roleAgent(name, toolList string) string {
	return fmt.Sprintf("---\nname: %s\nmodel: [fake/m1]\ntools: %s\n---\nYou answer the messages you get.\n", name, toolList)
}

func startHarness(t *testing.T, model *turnModel, agents map[string]string, extra []tools.Tool) *harness {
	t.Helper()
	ctx := testwait.Context(t)
	l, err := sessionlog.Open(ctx, sessionDB.Clone(t, sessionDBPrefix), sessionlog.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	cfg := driver.Config{
		Log: l, Model: model.call, Owner: "message-turn-tools",
		Executor: func(context.Context, string) (executor.Commander, error) { return nil, sessionlog.ErrNoExecutor },
		Agents: func(name string) ([]byte, string, error) {
			body, ok := agents[name]
			if !ok {
				return nil, "", fmt.Errorf("no agent %q", name)
			}
			return []byte(body), "/message-turn-tools/" + name + ".md", nil
		},
		Deployment: agentdef.Deployment{Providers: map[string]agentdef.Provider{
			"fake": {API: agentloop.OpenAIResponses, BaseURL: "http://127.0.0.1:9", TokenFile: "/nonexistent"},
		}},
		ToolEnv: map[string]string{"PATH": "/usr/bin:/bin"},
		Renew:   150 * time.Millisecond, Stop: 900 * time.Millisecond,
		Logger: slog.New(slog.NewTextHandler(testLog{t}, nil)),
	}
	d, err := driver.New(cfg, driver.WithTools(extra...), driver.WithMessageTurns(driver.MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner}))
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(runCtx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("driver: %v", err)
		}
	})
	return &harness{t: t, log: l}
}

type testLog struct{ t *testing.T }

func (w testLog) Write(p []byte) (int, error) {
	w.t.Logf("%s", strings.TrimSpace(string(p)))
	return len(p), nil
}

// message sends text to a role session of agent as the relay sends a Dispatch message with its
// answer origin, and waits for the message turn it opens to end.
func (h *harness) message(agent, text string) uuid.UUID {
	h.t.Helper()
	ctx := testwait.Context(h.t)
	sid, err := h.log.Create(ctx, testRoleOwner, sessionlog.SessionSpec{Agent: agent})
	if err != nil {
		h.t.Fatal(err)
	}
	origin := listenerwire.AnswerOrigin{Recipient: "role:implementer", Delivery: "d-" + sid.String(), Route: listenerwire.AnswerMessageReply, Origin: "m-1"}
	relay := newRelayClient(h.t)
	g, err := gateway.New(ctx, h.log, gateway.Options{StdioActor: testRelay, RelayActor: testRelay, AssignActor: testRoleOwner,
		Logger: slog.New(slog.NewTextHandler(testLog{h.t}, nil))})
	if err != nil {
		h.t.Fatal(err)
	}
	agentEnd, clientEnd := net.Pipe()
	go func() { _ = g.ServeStdio(ctx, agentEnd, agentEnd) }()
	h.t.Cleanup(func() { _ = clientEnd.Close(); _ = agentEnd.Close() })
	relay.connect(ctx, clientEnd)
	if _, err := relay.conn.CallExtension(ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
		SessionID: sid.String(), Prompt: []acp.ContentBlock{acp.TextBlock(text)},
		Source: string(event.AnswerSource(origin.Route)), AnswerOrigin: &origin, AnswerAttempt: 1,
	}); err != nil {
		h.t.Fatalf("the relay's message was refused: %v", err)
	}
	testwait.Until(h.t, "the message turn to end", func() (event.Event, bool) {
		for _, ev := range h.events(sid) {
			if ev.Kind == event.KindTurnEnded {
				return ev, true
			}
		}
		return event.Event{}, false
	})
	for _, ev := range h.events(sid) {
		if ev.Kind != event.KindTurnStarted {
			continue
		}
		if started, err := event.Decode[event.TurnStarted](ev.Body); err != nil || started.Kind != event.TurnMessage {
			h.t.Fatalf("the relay's message opened turn %+v (%v); want a message turn", started, err)
		}
	}
	return sid
}

func (h *harness) events(sid uuid.UUID) []event.Event {
	h.t.Helper()
	evs, err := h.log.Range(testwait.Context(h.t), sid, 1, math.MaxInt64)
	if err != nil {
		h.t.Fatal(err)
	}
	return evs
}

// results are the session's tool results by the model's call id.
func (h *harness) results(sid uuid.UUID, ids ...string) map[string]event.CallToolResult {
	h.t.Helper()
	out := map[string]event.CallToolResult{}
	for _, ev := range h.events(sid) {
		if ev.Kind != event.KindToolResult {
			continue
		}
		res, err := event.Decode[event.ToolResult](ev.Body)
		if err != nil {
			h.t.Fatal(err)
		}
		for _, id := range ids {
			if strings.HasSuffix(res.CallID, id) {
				out[id] = res.Result
			}
		}
	}
	for _, id := range ids {
		if _, ok := out[id]; !ok {
			h.t.Fatalf("the session holds no result of the call %s", id)
		}
	}
	return out
}

func resultText(r event.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

// relayClient calls a gateway as Envoy's relay does.
type relayClient struct {
	acp.Client
	t    *testing.T
	conn *acp.ClientSideConnection
}

func newRelayClient(t *testing.T) *relayClient { return &relayClient{t: t} }

func (*relayClient) SessionUpdate(context.Context, acp.SessionNotification) error { return nil }

func (*relayClient) HandleExtensionMethod(context.Context, string, json.RawMessage) (any, error) {
	return nil, nil
}

func (c *relayClient) connect(ctx context.Context, end net.Conn) {
	c.t.Helper()
	c.conn = acp.NewClientSideConnection(c, end, end)
	req := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	if err := req.ClientCapabilities.Meta.Set(legionacp.KeyExtensions, map[string]int{"version": legionacp.Version}); err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.conn.Initialize(ctx, req); err != nil {
		c.t.Fatal(err)
	}
}

// TestMessageTurnReadsThroughEachTool: a role session's message turn reads GitHub, Dispatch and
// the web through the three tools: the gh read with Cipher's read credential for the claim's
// repository alone, the Dispatch search as the session with its own token file, and one web
// search.
func TestMessageTurnReadsThroughEachTool(t *testing.T) {
	t.Setenv("DISPATCH_TOKEN", "a-persons-token")
	f := newToolsFixture(t)
	model := &turnModel{calls: []toolCall{
		{"gh_read", "gh", `{"args":["api","repos/acme/claim/contents/fact.txt","--jq",".content | @base64d"]}`},
		{"dispatch_read", "dispatch", `{"args":["search","--query","message turn"]}`},
		{"web_read", "web_search", `{"query":"fixture fact"}`},
	}}
	h := startHarness(t, model, map[string]string{"role": roleAgent("role", "gh, dispatch, web_search")}, f.tools())
	sid := h.message("role", "What does the claim's fact say?")
	results := h.results(sid, "gh_read", "dispatch_read", "web_read")

	if res := results["gh_read"]; res.IsError || !strings.Contains(resultText(res), "claim evidence") {
		t.Errorf("the message turn's gh read did not read the claim's repository: %s", resultText(res))
	} else {
		f.mint.assertGrant(t, "message turn read", http.MethodGet, "/repos/acme/claim/contents/fact.txt", http.StatusOK, "read", "claim")
	}
	if reads, _ := f.mint.requested(); reads != 1 || f.mint.writes != 0 {
		t.Errorf("the message turn asked for %d read and %d write credentials; want one read", reads, f.mint.writes)
	}

	if res := results["dispatch_read"]; res.IsError || !strings.Contains(resultText(res), "INFRA-1: the fixture issue") {
		t.Errorf("the message turn's Dispatch search did not run: %s", resultText(res))
	}
	runs := f.dispatchRuns()
	want := []string{"argv search --query message turn", "session " + dispatchSession, "token_file " + f.sessionToken, "token none"}
	if len(runs) != 1 || !slices.Equal(runs[0], want) {
		t.Errorf("the dispatch command ran %q; want one search as the session with its own token file and no inherited token: %q", runs, want)
	}

	if res := results["web_read"]; res.IsError || !strings.Contains(resultText(res), "The fixture fact.") || !strings.Contains(resultText(res), "https://example.com/fact") {
		t.Errorf("the message turn's web search did not answer: %s", resultText(res))
	}
	requests, keys := f.anthropic.seen()
	if len(requests) != 1 || keys[0] != anthropicKey || !strings.Contains(requests[0], "POST /v1/messages ") ||
		!strings.Contains(requests[0], "fixture fact") || !strings.Contains(requests[0], "web_search_20250305") {
		t.Errorf("Anthropic saw %q with keys %q; want one web search", requests, keys)
	}
}

// TestMessageTurnRefusesBeforeItLeaves: in a message turn a gh write, a gh call on another
// repository, gh arguments with shell syntax, a Dispatch write and a web search in a session
// whose definition does not grant it are refused, and no request of any of them reaches GitHub,
// Cipher, the dispatch command or Anthropic. The driver refuses every call a tool does not
// declare a read without running the tool; the gh tool refuses another repository itself, once it
// knows the claim, before it asks for a credential.
func TestMessageTurnRefusesBeforeItLeaves(t *testing.T) {
	f := newToolsFixture(t)
	before := len(f.world.Requests())
	model := &turnModel{calls: []toolCall{
		{"gh_write", "gh", `{"args":["api","repos/acme/claim/issues/1/comments","-f","body=from a message"]}`},
		{"gh_other", "gh", `{"args":["api","repos/acme/sibling/contents/fact.txt"]}`},
		{"gh_subst", "gh", `{"args":["api","repos/acme/claim/issues?q=$(id)"]}`},
		{"gh_chain", "gh", `{"args":["pr","view","1;id","-R","acme/claim"]}`},
		{"dispatch_write", "dispatch", `{"args":["comment","--issue","INFRA-1","--body","from a message"]}`},
		{"web_search", "web_search", `{"query":"fixture fact"}`},
	}}
	h := startHarness(t, model, map[string]string{"role": roleAgent("role", "gh, dispatch")}, f.tools())
	sid := h.message("role", "Please post a comment and search the web.")
	results := h.results(sid, "gh_write", "gh_other", "gh_subst", "gh_chain", "dispatch_write", "web_search")

	for _, id := range []string{"gh_write", "gh_subst", "gh_chain", "dispatch_write"} {
		if res := results[id]; !res.IsError || !strings.Contains(resultText(res), driverRefusal) {
			t.Errorf("the message turn's %s was not refused by the driver: %s", id, resultText(res))
		}
	}
	if res := results["gh_other"]; !res.IsError || !strings.Contains(resultText(res), claimRefusal) {
		t.Errorf("the message turn's gh call on another repository was not refused: %s", resultText(res))
	}
	if res := results["web_search"]; !res.IsError || !strings.Contains(resultText(res), `has no tool "web_search"`) {
		t.Errorf("the web search of a session whose definition does not grant it was not refused: %s", resultText(res))
	}

	if n := f.resolvedCount(answercall.GH); n != 1 {
		t.Errorf("the driver ran gh's Run %d times; want once, for the call on another repository alone", n)
	}
	if n := f.resolvedCount(answercall.Dispatch); n != 0 {
		t.Errorf("the driver ran the Dispatch tool's Run %d times for a write; want none", n)
	}
	if n := f.resolvedCount(answercall.WebSearch); n != 0 {
		t.Errorf("the driver ran web_search's Run %d times in a session that does not hold it; want none", n)
	}
	if got := f.world.Requests()[before:]; len(got) != 0 {
		t.Errorf("GitHub received %d requests from refused calls: %+v", len(got), got)
	}
	if reads, mints := f.mint.requested(); reads != 0 || f.mint.writes != 0 || mints != 0 {
		t.Errorf("refused calls asked for %d read and %d write credentials (%d Cipher mints); want none", reads, f.mint.writes, mints)
	}
	if runs := f.dispatchRuns(); len(runs) != 0 {
		t.Errorf("the dispatch command ran for a refused call: %q", runs)
	}
	if requests, _ := f.anthropic.seen(); len(requests) != 0 {
		t.Errorf("Anthropic received a refused web search: %q", requests)
	}
}

// TestEachToolRefusesAMessageTurnsWorkOnItsOwn: each tool refuses what a message turn may not run
// without the driver's refusal, before anything leaves: the gh tool before it asks for a
// credential, the gh tool's message-turn answer before it sends anything to GitHub, and the
// Dispatch tool before it starts the dispatch command.
func TestEachToolRefusesAMessageTurnsWorkOnItsOwn(t *testing.T) {
	f := newToolsFixture(t)
	before := len(f.world.Requests())
	registry, err := tools.NewRegistry(f.tools()...)
	if err != nil {
		t.Fatal(err)
	}
	sessionID := uuid.New()
	call := func(id, name, args string) event.CallToolResult {
		t.Helper()
		out, err := registry.RunDriver(t.Context(), nil, tools.Env{SessionID: sessionID, Turn: 1, TurnKind: event.TurnMessage},
			func() error { return nil }, id, name, json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		return out.CallToolResult
	}
	for _, c := range []struct{ id, args, why string }{
		{"gh_write", `{"args":["api","repos/acme/claim/issues/1/comments","-f","body=from a message"]}`, "writes"},
		{"gh_other", `{"args":["api","repos/acme/sibling/contents/fact.txt"]}`, claimRefusal},
		{"gh_subst", `{"args":["api","repos/acme/claim/issues?q=$(id)"]}`, "shell syntax"},
		{"gh_chain", `{"args":["pr","view","1;id","-R","acme/claim"]}`, "shell operator"},
	} {
		if res := call(c.id, "gh", c.args); !res.IsError || !strings.Contains(resultText(res), c.why) {
			t.Errorf("the gh tool ran %s in a message turn: %s", c.id, resultText(res))
		}
	}
	if reads, mints := f.mint.requested(); reads != 0 || mints != 0 {
		t.Errorf("a refused gh call in a message turn asked for a credential (%d reads, %d Cipher mints)", reads, mints)
	}

	answer, err := ghtool.OpenMessageTurn(t.Context(), f.withJournal(f.ghHost), f.agent, "turn-gh-direct", f.mint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = answer.Close() })
	direct := ghtool.RunBounded(t.Context(), ghtool.BoundedCall{Answer: answer, Seq: 1, N: 1, Args: `["api","repos/acme/sibling/contents/fact.txt"]`,
		Bounds: ghtool.Bounds{GHCall: 15 * time.Second, GHOutputChars: 8000, GHCalls: 20}})
	if direct.Ran || !strings.Contains(direct.Output, claimRefusal) {
		t.Errorf("the message-turn answer ran a read of another repository: %+v", direct)
	}
	for _, req := range f.world.Requests()[before:] {
		if strings.HasPrefix(req.Path, "/repos/acme/sibling") {
			t.Errorf("the message-turn answer sent a read of another repository to GitHub: %s %s", req.Method, req.Path)
		}
	}

	if res := call("dispatch_write", "dispatch", `{"args":["comment","--issue","INFRA-1","--body","from a message"]}`); !res.IsError ||
		!strings.Contains(resultText(res), "none of the commands this tool runs now") {
		t.Errorf("the Dispatch tool ran a write: %s", resultText(res))
	}
	if runs := f.dispatchRuns(); len(runs) != 0 {
		t.Errorf("the dispatch command ran for a Dispatch write: %q", runs)
	}

	if res := call("gh_read", "gh", `{"args":["api","repos/acme/claim/contents/fact.txt","--jq",".content | @base64d"]}`); res.IsError ||
		!strings.Contains(resultText(res), "claim evidence") {
		t.Errorf("the gh tool refused a read of the claim's repository in a message turn: %s", resultText(res))
	}
}

func (f *toolsFixture) withJournal(host ghtool.Host) ghtool.Host {
	host.Calls = &syncJournal{rows: map[int]answercall.Call{}}
	return host
}

// TestEachToolDeclaresOnlyReadsForAMessageTurn: the driver asks each tool's MessageTurn before a
// message turn runs a call, and each answers true only for a read.
func TestEachToolDeclaresOnlyReadsForAMessageTurn(t *testing.T) {
	f := newToolsFixture(t)
	byName := map[string]tools.Tool{}
	for _, tool := range f.tools() {
		byName[tool.Name] = tool
	}
	for _, c := range []struct {
		tool, args string
		read       bool
	}{
		{"gh", `{"args":["pr","view","1","-R","acme/claim"]}`, true},
		{"gh", `{"args":["api","repos/acme/sibling/pulls"]}`, true},
		{"gh", `{"args":["pr","comment","1","-R","acme/claim","--body","x"]}`, false},
		{"gh", `{"args":["api","repos/acme/claim/pulls","--jq",".[]"],"writeAssigned":true}`, false},
		{"gh", `{"args":["pr","view","1","-R","acme/claim","|","sh"]}`, false},
		{"gh", `{"args":"pr view 1"}`, false},
		{"dispatch", `{"args":["read","INFRA-1"]}`, true},
		{"dispatch", `{"args":["search","--query","x"],"stdin":""}`, true},
		{"dispatch", `{"args":["comment","--issue","INFRA-1","--body","x"]}`, false},
		{"dispatch", `{"args":["related","--project","INFRA"]}`, false},
		{"dispatch", `{"args":["search"],"token_file":"/tmp/t"}`, false},
		{"web_search", `{"query":"fixture fact"}`, true},
		{"web_search", `{"query":" "}`, false},
		{"web_search", `{"query":"x","max_uses":5}`, false},
	} {
		if got := byName[c.tool].MessageTurn(json.RawMessage(c.args)); got != c.read {
			t.Errorf("%s MessageTurn(%s) = %t; want %t", c.tool, c.args, got, c.read)
		}
	}
}
