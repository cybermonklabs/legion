package compact

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

const handoffExample = "## Goal \r\nFind the location of the plum crate."

// A run outside Bazel builds mockmodel once for the package; Bazel names its runfile instead.
var mockmodelBuild struct {
	once      sync.Once
	dir, path string
	err       error
}

func TestMain(m *testing.M) {
	code := m.Run()
	if mockmodelBuild.dir != "" {
		if err := os.RemoveAll(mockmodelBuild.dir); err != nil {
			fmt.Fprintln(os.Stderr, "remove the built mockmodel:", err)
			code = max(code, 1)
		}
	}
	os.Exit(code)
}

func TestHandoffWritesDocument(t *testing.T) {
	endpoint := handoffMockModel(t, map[string]any{"text": handoffExample, "calls": []any{map[string]any{
		"name": "read", "input": map[string]string{"path": "inventory.txt"},
	}}})
	in := handoffTestInput(agentloop.AnthropicMessages, endpoint.url, true)
	in.Window.ToolChanges = []agentloop.ToolChange{{After: 0, Allowed: []string{"read"}}}
	var calls int
	in.Models = func(ctx context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
		calls++
		if req.System != in.Window.System || req.ToolChoice != in.Window.ToolChoice ||
			!reflect.DeepEqual(req.Tools, in.Window.Tools) || req.Model.Effort != in.Model.Model.Effort {
			t.Fatal("the side request changed the window head or model effort")
		}
		want := append(slices.Clone(in.Window.History), in.Window.Input...)
		if !reflect.DeepEqual(req.History, want) {
			t.Fatalf("request history = %+v; want the full window %+v", req.History, want)
		}
		wantChanges := []agentloop.ToolChange{
			{After: 0, Allowed: []string{"read"}},
			{After: 4, Allowed: []string{}},
		}
		if !reflect.DeepEqual(req.ToolChanges, wantChanges) {
			t.Fatalf("handoff tool changes = %+v; want %+v", req.ToolChanges, wantChanges)
		}
		if len(req.Input) != 1 || req.Input[0].Role != agentloop.User || len(req.Input[0].Blocks) != 1 ||
			req.Input[0].Blocks[0].Kind != agentloop.TextBlock || req.Input[0].Blocks[0].Text != handoffDocument || req.OutputTokens != 16_384 {
			t.Fatal("expected the handoff instruction as one new user message and a 16,384-token output budget")
		}
		return agentloop.Call(ctx, req)
	}
	in.Estimate = func(name Name, result Result) (int, error) {
		if name != "handoff" || len(result.WindowItems) != 1 {
			t.Fatalf("estimated candidate %q with %d opening items", name, len(result.WindowItems))
		}
		return 81, nil
	}
	res, err := NewHandoff().Run(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || res.TokensAfter != 81 || res.Usage == nil || !res.Usage.Metered || res.Usage.Output == 0 {
		t.Fatalf("%d model calls, candidate %+v", calls, res)
	}
	item := res.WindowItems[0]
	if item.Type != event.ItemMessage || item.Role != event.RoleUser || len(item.Content) != 1 || item.Content[0].Type != "input_text" {
		t.Fatalf("candidate opening = %+v; want one user text message", item)
	}
	before, after, ok := strings.Cut(handoffSummaryContext, "{{summary}}")
	if text := item.Content[0].Text; !ok || text != before+handoffExample+after {
		t.Fatalf("candidate did not put the returned document in place of the summary: %q", text)
	}
	endpoint.one(t)
}

func TestHandoffRejects(t *testing.T) {
	for _, tc := range []struct {
		name string
		step map[string]any
	}{
		{"tool only", map[string]any{"calls": []any{map[string]any{"name": "read", "input": map[string]string{"path": "inventory.txt"}}}}},
		{"no Goal heading", map[string]any{"text": "The notation ## Goal is not a heading.\n## Goalkeeper"}},
		{"max_tokens", map[string]any{"text": handoffExample, "stop": "max_tokens"}},
		{"provider refusal", map[string]any{"text": handoffExample, "stop": "refusal"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := handoffMockModel(t, tc.step)
			in := handoffTestInput(agentloop.AnthropicMessages, endpoint.url, true)
			in.Estimate = func(Name, Result) (int, error) { t.Fatal("estimated a rejected candidate"); return 0, nil }
			res, err := NewHandoff().Run(t.Context(), in)
			if err == nil || len(res.WindowItems) != 0 || res.Usage == nil || !res.Usage.Metered {
				t.Fatalf("Run = %+v, %v; want no candidate but recorded usage", res, err)
			}
			endpoint.one(t) // A second request would feed the tool's result back to the model.
		})
	}
	for _, stop := range []string{"max_tokens", "length"} {
		t.Run("raw_"+stop, func(t *testing.T) {
			in := handoffTestInput(agentloop.OpenAIChat, "", false)
			in.Models = func(context.Context, agentloop.CallRequest) (agentloop.CallResult, error) {
				return agentloop.CallResult{FinishRaw: stop, Step: agentloop.Step{
					Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: handoffExample}},
				}}, nil
			}
			if res, err := NewHandoff().Run(t.Context(), in); err == nil || len(res.WindowItems) != 0 {
				t.Fatalf("Run with raw stop %q = %+v, %v; want no candidate", stop, res, err)
			}
		})
	}
}

func TestHandoffJoinsTextBlocks(t *testing.T) {
	in := handoffTestInput(agentloop.AnthropicMessages, "", true)
	in.Models = func(context.Context, agentloop.CallRequest) (agentloop.CallResult, error) {
		return agentloop.CallResult{Step: agentloop.Step{Blocks: []agentloop.Block{
			{Kind: agentloop.TextBlock, Text: "Read before writing."},
			{Kind: agentloop.ToolCallBlock, ToolCallID: "toolu_1", Name: "read", Input: json.RawMessage(`{"path":"inventory.txt"}`)},
			{Kind: agentloop.TextBlock, Text: handoffExample},
		}}}, nil
	}
	res, err := NewHandoff().Run(t.Context(), in)
	before, after, ok := strings.Cut(handoffSummaryContext, "{{summary}}")
	if err != nil || !ok || len(res.WindowItems) != 1 || len(res.WindowItems[0].Content) != 1 ||
		res.WindowItems[0].Content[0].Text != before+"Read before writing.\n"+handoffExample+after {
		t.Fatalf("Run = %+v, %v; want the text blocks joined by a newline", res, err)
	}
}

func TestHandoffUnavailableOnOverflow(t *testing.T) {
	in := handoffTestInput(agentloop.AnthropicMessages, "", true)
	in.Window = modelcall.Request{System: "abcd"} // One estimated token, no other input.
	for _, tc := range []struct {
		limit int
		want  bool
	}{{16_384, false}, {16_385, true}, {0, true}} {
		in.Model.Entry.ContextWindow = tc.limit
		ok, why := NewHandoff().Available(in)
		if ok != tc.want || (why == "") != tc.want {
			t.Errorf("context window %d: got (%t, %q), want available %t", tc.limit, ok, why, tc.want)
		}
	}
}

func TestHandoffWithdrawsEveryTool(t *testing.T) {
	for _, row := range []struct {
		kind    agentloop.Kind
		changes bool
	}{{agentloop.AnthropicMessages, true}, {agentloop.OpenAIResponses, true}, {agentloop.OpenAIChat, false}} {
		t.Run(string(row.kind), func(t *testing.T) {
			anthropic := row.kind == agentloop.AnthropicMessages
			var endpoint handoffEndpoint
			if anthropic {
				endpoint = handoffMockModel(t, map[string]any{"text": handoffExample})
			} else {
				endpoint = recordHandoffRequests(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					// Withdrawal is decided on the request; no successful reply is needed to test it.
					http.Error(w, `{"error":{"message":"request recorded"}}`, http.StatusBadRequest)
				}))
			}
			in := handoffTestInput(row.kind, endpoint.url, row.changes)
			base, err := agentloop.Call(t.Context(), agentloop.CallRequest{
				Model: in.Model.Model, System: in.Window.System, Tools: in.Window.Tools, ToolChoice: in.Window.ToolChoice,
				History: append(slices.Clone(in.Window.History), in.Window.Input...),
				Input:   []agentloop.Message{handoffTestMessage(agentloop.User, handoffDocument)},
				Time:    in.Window.Time, OutputTokens: 16_384,
			})
			if err != nil || (base.Fault == "") != anthropic {
				t.Fatalf("baseline outcome = %+v, %v", base, err)
			}
			baseline := endpoint.one(t)
			if _, err := NewHandoff().Run(t.Context(), in); (err == nil) != anthropic {
				t.Fatalf("handoff returned %v", err)
			}
			changed := endpoint.one(t)
			if len(baseline.body["tools"]) == 0 || !bytes.Equal(baseline.body["tools"], changed.body["tools"]) {
				t.Errorf("the handoff request's prefix changed: tools before %s, after %s", baseline.body["tools"], changed.body["tools"])
			}
			member := "messages"
			if row.kind == agentloop.OpenAIResponses {
				member = "input"
			}
			before, after := handoffMessages(t, baseline, member), handoffMessages(t, changed, member)
			prefix := after
			hasRemoval := anthropic && len(after) == len(before)+1
			if hasRemoval {
				prefix = after[:len(before)]
			}
			if !slices.EqualFunc(before, prefix, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
				t.Errorf("the handoff request's prefix changed: %s before %s, after %s", member, before, prefix)
			}
			if !anthropic {
				for _, field := range []string{"instructions", "reasoning", "reasoning_effort"} {
					if !bytes.Equal(baseline.body[field], changed.body[field]) {
						t.Errorf("the handoff request's prefix changed: %s", field)
					}
				}
				if string(changed.body["tool_choice"]) != `"none"` {
					t.Errorf("tool_choice = %s, want %q", changed.body["tool_choice"], "none")
				}
				return
			}
			if !slices.Contains(strings.Split(strings.Join(changed.header.Values("anthropic-beta"), ","), ","), "inline-tools-2026-09-15") {
				t.Errorf("anthropic-beta = %q, missing inline tools", changed.header.Values("anthropic-beta"))
			}
			if !bytes.Equal(baseline.body["system"], changed.body["system"]) ||
				!bytes.Equal(baseline.body["tool_choice"], changed.body["tool_choice"]) ||
				!bytes.Equal(baseline.body["output_config"], changed.body["output_config"]) ||
				!bytes.Equal(baseline.body["thinking"], changed.body["thinking"]) {
				t.Error("the handoff request's prefix changed: system prompt, tool choice or reasoning settings")
			}
			if !hasRemoval {
				t.Fatalf("baseline sent %d messages, handoff sent %d; want one additional withdrawal message", len(before), len(after))
			}
			var removal struct {
				Role    string
				Content []struct {
					Type string
					Tool struct{ Type, Name string }
				}
			}
			if err := json.Unmarshal(after[len(before)], &removal); err != nil || removal.Role != "system" {
				t.Fatalf("expected a tool withdrawal after the user instruction: %s", after[len(before)])
			}
			var removed []string
			for _, block := range removal.Content {
				if block.Type != "tool_removal" || block.Tool.Type != "tool_reference" {
					t.Errorf("not a tool_removal block: %+v", block)
				}
				removed = append(removed, block.Tool.Name)
			}
			if !slices.Equal(removed, []string{"read", "write"}) {
				t.Errorf("withdrew %v, want [read write]", removed)
			}
		})
	}
}

func handoffTestInput(kind agentloop.Kind, baseURL string, toolChanges bool) Input {
	return Input{
		Model: modelcall.Route{Model: agentloop.Model{ID: "handoff-test", Effort: "medium", ToolChanges: toolChanges,
			Endpoint: agentloop.Endpoint{Kind: kind, BaseURL: baseURL, Token: func(context.Context) (string, error) { return "test", nil }},
		}},
		Window: modelcall.Request{
			System: "Keep track of the inventory.", Time: 10 * time.Second,
			History: []agentloop.Message{
				handoffTestMessage(agentloop.User, "What arrived today?"),
				handoffTestMessage(agentloop.Assistant, "A shipment of plums."),
			},
			Input: []agentloop.Message{
				handoffTestMessage(agentloop.User, "Which manifest lists it?"),
				handoffTestMessage(agentloop.Assistant, "The manifest is in inventory.txt."),
			},
			Tools: []agentloop.ToolSpec{
				{Name: "read", Description: "Read a file", Schema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)},
				{Name: "write", Description: "Write a file", Schema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)},
			},
		},
		Models:   agentloop.Call,
		Estimate: func(Name, Result) (int, error) { return 0, nil },
	}
}

func handoffTestMessage(role agentloop.Role, text string) agentloop.Message {
	return agentloop.Message{Role: role, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: text}}}
}

type handoffWireRequest struct {
	body   map[string]json.RawMessage
	header http.Header
}

type handoffEndpoint struct {
	url      string
	requests chan handoffWireRequest
}

func (e handoffEndpoint) one(t *testing.T) handoffWireRequest {
	t.Helper()
	if len(e.requests) != 1 {
		t.Fatalf("model endpoint received %d requests, want one", len(e.requests))
	}
	return <-e.requests
}

func handoffMessages(t *testing.T, req handoffWireRequest, member string) []json.RawMessage {
	t.Helper()
	var messages []json.RawMessage
	if err := json.Unmarshal(req.body[member], &messages); err != nil || len(messages) == 0 {
		t.Fatalf("expected a nonempty %s array: %s (%v)", member, req.body[member], err)
	}
	return messages
}

func recordHandoffRequests(t *testing.T, next http.Handler) handoffEndpoint {
	t.Helper()
	requests := make(chan handoffWireRequest, 8)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		var record map[string]json.RawMessage
		if err != nil || json.Unmarshal(body, &record) != nil {
			http.Error(w, "expected a JSON request", http.StatusBadRequest)
			return
		}
		select {
		case requests <- handoffWireRequest{body: record, header: r.Header.Clone()}:
		default:
			http.Error(w, "too many model requests", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return handoffEndpoint{url: s.URL, requests: requests}
}

func handoffMockModel(t *testing.T, step map[string]any) handoffEndpoint {
	t.Helper()
	dir := t.TempDir()
	binary := os.Getenv("LEGION_HARNESS_E2E_MOCKMODEL")
	switch {
	case binary == "":
		mockmodelBuild.once.Do(func() {
			if mockmodelBuild.dir, mockmodelBuild.err = os.MkdirTemp("", "handoff-mockmodel-"); mockmodelBuild.err != nil {
				return
			}
			mockmodelBuild.path = filepath.Join(mockmodelBuild.dir, "mockmodel")
			if out, err := exec.Command("go", "build", "-o", mockmodelBuild.path, "../e2e/mockmodel").CombinedOutput(); err != nil {
				mockmodelBuild.err = fmt.Errorf("build mockmodel: %v\n%s", err, out)
			}
		})
		if mockmodelBuild.err != nil {
			t.Fatal(mockmodelBuild.err)
		}
		binary = mockmodelBuild.path
	case !filepath.IsAbs(binary):
		binary = filepath.Join(os.Getenv("TEST_SRCDIR"), binary)
	}
	scenario := filepath.Join(dir, "scenario.json")
	data, err := json.Marshal(map[string]any{"default": []any{step}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scenario, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "--scenario", scenario, "--listen", "127.0.0.1:0")
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("mockmodel did not print its listening URL: %v", err)
	}
	upstream, err := url.Parse(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	return recordHandoffRequests(t, httputil.NewSingleHostReverseProxy(upstream))
}
