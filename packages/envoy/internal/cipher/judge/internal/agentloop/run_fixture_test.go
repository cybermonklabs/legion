package agentloop

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The prices the fixture's models charge, in USD per million tokens.
var (
	anthropicPrice = Price{Input: 5, Output: 25, CacheWrite: 6.25, CacheRead: 0.5}
	openaiPrice    = Price{Input: 2, Output: 10, CacheWrite: 2.5, CacheRead: 0.1}
)

// toolName is the name of the one tool every fixture registers.
const toolName = "read"

// recordingTool is the fixture's tool: it records every call it is given and answers with the
// output naming it. onCall, where a test sets one, runs inside the call before it answers.
type recordingTool struct {
	mu     sync.Mutex
	calls  []ToolCall
	onCall func(ToolCall)
}

func (r *recordingTool) register() Tool {
	return Tool{
		Name:        toolName,
		Description: "Read a file.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`),
		Run: func(_ context.Context, call ToolCall) (string, bool) {
			r.mu.Lock()
			r.calls = append(r.calls, call)
			onCall := r.onCall
			r.mu.Unlock()
			if onCall != nil {
				onCall(call)
			}
			return "the contents of " + string(call.Input), false
		},
	}
}

// made are the calls the tool was given, in order.
func (r *recordingTool) made() []ToolCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ToolCall(nil), r.calls...)
}

// fixture is one run against a stand-in: the request, the tool it registers and the path of the
// file its endpoint reads its token from, which a test may rewrite between calls.
type fixture struct {
	req   Request
	tool  *recordingTool
	token string
}

// newFixture is a request against s on the protocol kind speaks, allowed calls model calls, with
// the one recording tool registered, a token read from a file on every attempt, the time bound
// the test binary's deadline leaves (runnerTime), and the fixtures' base transport (fixtureBase).
func newFixture(t *testing.T, s *standIn, kind Kind, calls int) *fixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	token := "standin-anthropic-token"
	if kind == OpenAIResponses {
		token = "standin-openai-token"
	}
	writeToken(t, path, token)
	tool := &recordingTool{}
	model := Model{
		Endpoint: Endpoint{Kind: kind, BaseURL: s.server.URL, Token: fileToken(path)},
		ID:       "claude-standin", Effort: "high", Price: anthropicPrice,
	}
	if kind == OpenAIResponses {
		model.Endpoint.BaseURL = s.server.URL + "/v1"
		model.ID, model.Price = "gpt-6.1-standin", openaiPrice
	}
	return &fixture{
		req: Request{
			Model:  model,
			System: "You answer the question with the tools you are given.",
			Input:  []Message{{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "What does note.txt say?"}}}},
			Tools:  []Tool{tool.register()},
			Bounds: Bounds{Time: runnerTime(t), Calls: calls, OutputTokens: 4000},
			base:   fixtureBase(t),
		},
		tool: tool, token: path,
	}
}

// fixtureBase is the base transport of a fixture's run or decision: a clone of
// http.DefaultTransport with no proxy, whose dial of a host under .invalid (RFC 6761) fails at
// once with the error a lookup that found no such host gives, and which dials every other address
// as the default transport does. A call to such a host then ends in the transport error the
// resolver's answer would have given, whatever the machine's resolver or proxy does, and its text
// names the host as net/http prints that error; a call to a stand-in is made as it was.
func fixtureBase(t *testing.T) http.RoundTripper {
	t.Helper()
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = nil
	dial := base.DialContext
	base.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if host, _, err := net.SplitHostPort(addr); err == nil && strings.HasSuffix(strings.ToLower(host), ".invalid") {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}}
		}
		return dial(ctx, network, addr)
	}
	t.Cleanup(base.CloseIdleConnections)
	return base
}

// runnerTime is the time bound of a fixture's run or decision, whose subject is not the time
// bound: what is left until the moment the test's waits give up (testwait.GiveUpAt, the test
// binary's deadline less the margin the waits leave), and never more than runnerTimeCap. A call
// that is merely slow on a loaded machine is then no time fault, and one that never answers still
// ends, as a fault the test reports by name, before go test's alarm panics the binary. Under
// -timeout 0 the binary has no deadline and the bound is runnerTimeCap. A row whose subject is
// the time bound runs on a clocktest.Fake and moves it past the bound itself
// (TestARunPastItsTimeBoundIsAFault). Where that moment has passed already, as when what ran
// before this row used the deadline up, runnerTime fails the test at once, saying so.
func runnerTime(t *testing.T) time.Duration {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return runnerTimeCap
	}
	left := time.Until(end)
	if left <= 0 {
		t.Fatalf("runnerTime: no time is left for a run: the moment the test's waits give up (testwait.GiveUpAt), %s, passed %s ago",
			end.Format(time.RFC3339Nano), -left)
	}
	return min(runnerTimeCap, left)
}

// runnerTimeCap is the most runnerTime gives: the bound under -timeout 0, where the binary has no
// deadline to derive one from, a day, far past any run against a stand-in.
const runnerTimeCap = 24 * time.Hour

// fakeStart is the moment a row's clocktest.Fake begins at: a whole second, so a wait an endpoint
// names in epoch seconds reads exactly against it.
var fakeStart = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

// ran is what one Run returned.
type ran struct {
	result Result
	err    error
}

// runApart starts Run of req under ctx on a goroutine of its own and returns the channel its
// outcome comes on, for a row that moves the run's clocktest.Fake while the run waits on it.
func runApart(ctx context.Context, req Request) <-chan ran {
	done := make(chan ran, 1)
	go func() {
		result, err := Run(ctx, req)
		done <- ran{result, err}
	}()
	return done
}

// returnedOrArmed waits for the first of two events: the run's return on done, or a timer armed
// on fake for at. It answers the run's outcome and true where the run returned first, and false
// where the timer was armed first.
func returnedOrArmed(t *testing.T, what string, done <-chan ran, fake *clocktest.Fake, at time.Time) (ran, bool) {
	t.Helper()
	var outcome ran
	returned := false
	testwait.Until(t, "the run's return, or "+what+" armed on its clock for "+at.Format(time.RFC3339Nano), func() (string, bool) {
		select {
		case outcome = <-done:
			returned = true
			return "the run returned", true
		default:
		}
		armed := fake.Armed()
		return fmt.Sprintf("the run's clock holds timers due at %v", armed), slices.ContainsFunc(armed, at.Equal)
	})
	return outcome, returned
}

// writeToken writes the endpoint's token to its file.
func writeToken(t *testing.T, path, token string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fileToken reads the endpoint's token from its file, as a caller holding a rotated key would.
func fileToken(path string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(raw)), nil
	}
}

// messages are an Anthropic request's messages.
func messages(t *testing.T, r recorded) []map[string]any {
	t.Helper()
	var body struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatal(err)
	}
	return body.Messages
}

// blocks are a message's content blocks.
func blocks(m map[string]any) []map[string]any {
	var out []map[string]any
	content, _ := m["content"].([]any)
	for _, b := range content {
		out = append(out, b.(map[string]any))
	}
	return out
}

// seen is one call the recording tool was given, as a test compares it.
type seen struct {
	index int
	id    string
	input string
}

func madeSeen(calls []ToolCall) []seen {
	out := make([]seen, len(calls))
	for i, c := range calls {
		out[i] = seen{index: c.Index, id: c.ID, input: string(c.Input)}
	}
	return out
}

// historySignature is the signature over the replayed history's thinking, with the characters a
// signature carries that JSON could escape.
const historySignature = "EqQBCkgIARABGAIiQL+/hist0ry==/sig"

// anthropicHistory is a conversation on Anthropic: a request, and a model turn of signed thinking
// and text.
func anthropicHistory() []Message {
	return []Message{
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "Write the plan."}}},
		{Role: Assistant, Blocks: []Block{
			{Kind: ThinkingBlock, Text: "The plan needs a migration.", Signature: historySignature},
			{Kind: TextBlock, Text: "The plan is written."},
		}},
	}
}

// threeCallAnthropic are the replies of a three-call run: thinking and a tool call, a second tool
// call, then the answer.
func threeCallAnthropic() []reply {
	return []reply{
		anthropicStream("tool_use", anthropicUsage{Input: 10, Output: 20, CacheWrite: 1000},
			anthropicThinking("Read the note.", "sig-step-1+/=="), anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
		anthropicStream("tool_use", anthropicUsage{Input: 3, Output: 15, CacheWrite: 50, CacheRead: 1000},
			anthropicToolUse("toolu_2", toolName, map[string]any{"path": "other.txt"})),
		anthropicStream("end_turn", anthropicUsage{Input: 2, Output: 30, CacheWrite: 40, CacheRead: 1050},
			anthropicText("The note says plum.")),
	}
}

// The encrypted reasoning of the OpenAI Responses history, as the caller kept it.
const (
	openaiHistoryOne = "gAAAAhist+/one=="
	openaiHistoryTwo = "gAAAAhist+/two=="
)

// openaiHistory is a conversation on OpenAI Responses: a request, a turn of reasoning and a tool
// call, that call's result, and a turn of reasoning and an answer.
func openaiHistory() []Message {
	return []Message{
		{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "Read note.txt."}}},
		{Role: Assistant, Blocks: []Block{
			{Kind: ReasoningBlock, Text: "Reading the note", ItemID: "rs_h1", Encrypted: openaiHistoryOne},
			{Kind: ToolCallBlock, ToolCallID: "call_h1", Name: toolName, Input: json.RawMessage(`{"path":"note.txt"}`)},
		}},
		{Role: ToolRole, Blocks: []Block{
			{Kind: ToolResultBlock, ToolCallID: "call_h1", Name: toolName, Content: []Block{{Kind: TextBlock, Text: "plum"}}},
		}},
		{Role: Assistant, Blocks: []Block{
			{Kind: ReasoningBlock, Text: "Answering", ItemID: "rs_h2", Encrypted: openaiHistoryTwo},
			{Kind: TextBlock, Text: "It says plum."},
		}},
	}
}

// inputItems are an OpenAI Responses request's input items.
func inputItems(t *testing.T, r recorded) []map[string]any {
	t.Helper()
	var body struct {
		Input []map[string]any `json:"input"`
	}
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatal(err)
	}
	return body.Input
}
