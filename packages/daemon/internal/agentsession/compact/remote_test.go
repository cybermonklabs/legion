package compact

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

func TestRemoteOpenAI(t *testing.T) {
	t.Parallel()
	fixture, wantRaw := remoteFixture(t, "openai", "response.output_item.done", "item")
	for _, tc := range []struct {
		name                     string
		modelLimit, normal, want int
	}{
		{"raise to provider minimum", 32000, 4096, 20000},
		{"cap at the model limit", 24000, 32000, 24000},
		{"keep configured output when model limit is unknown", 0, 28000, 28000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, sent := remoteStandIn(t, agentloop.OpenAIResponses, http.StatusOK, fixture)
			in.Model.Model.ID, in.Model.Route.Model = "gpt-6-sol", "gpt-6-sol"
			in.Model.Entry.OutputLimit, in.Window.OutputTokens = tc.modelLimit, tc.normal
			frame := []byte("preserve referenced frame bytes")
			in.Readable = []event.Item{{Type: event.ItemMessage, Role: event.RoleUser,
				Content: event.Parts{{Type: "input_image", ImageURL: "legion-frame:0"}}}}
			in.Source.Checkpoint = &event.Checkpoint{Frames: 1}
			if err := in.Source.SetFrames([][]byte{frame}); err != nil {
				t.Fatal(err)
			}
			method := NewRemote()
			if method.Name() != "remote" {
				t.Fatalf("method name = %q", method.Name())
			}
			if ok, why := method.Available(in); !ok {
				t.Fatalf("openai remote unavailable: %s", why)
			}
			result, err := method.Run(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(result.Raw, wantRaw) || !reflect.DeepEqual(result.WindowItems, in.Readable) || !reflect.DeepEqual(result.Frames, [][]byte{frame}) {
				t.Fatal("checkpoint did not keep the native item, the readable opening and its frame")
			}
			wantProvider := event.ProviderRef{Provider: "gateway", API: "openai-responses", ModelID: "gpt-6-sol", ServedModel: "gpt-6.1-sol", APIVersion: "route-version"}
			wantProvider.ReplayScope = in.Model.ReplayScope()
			if result.Provider == nil || !reflect.DeepEqual(*result.Provider, wantProvider) || result.TokensAfter != 37 || result.Usage == nil || !result.Usage.Metered {
				t.Fatalf("checkpoint provider = %+v, estimated tokens = %d, usage = %+v", result.Provider, result.TokensAfter, result.Usage)
			}
			wire := sent(t)
			if wire.body["max_output_tokens"] != float64(tc.want) || wire.body["tool_choice"] != "none" || wire.body["model"] != "gpt-6-sol" {
				t.Errorf("max_output_tokens = %v, tool_choice = %v, model = %v", wire.body["max_output_tokens"], wire.body["tool_choice"], wire.body["model"])
			}
			tools, _ := wire.body["tools"].([]any)
			wantTools := []any{map[string]any{"type": "function", "name": "inventory", "description": "Read inventory",
				"parameters": map[string]any{"type": "object", "properties": map[string]any{}}, "strict": false}}
			if !reflect.DeepEqual(tools, wantTools) {
				t.Errorf("tools = %#v; want %#v", tools, wantTools)
			}
			items, _ := wire.body["input"].([]any)
			if len(items) != 4 || !reflect.DeepEqual(items[3], map[string]any{"type": "compaction_trigger"}) {
				t.Fatalf("input did not send the complete window followed by a compaction trigger: %v", items)
			}
			input, _ := json.Marshal(items[:3])
			for _, text := range []string{"The system prompt", "Covered history", "Latest covered input"} {
				if !bytes.Contains(input, []byte(text)) {
					t.Errorf("compaction request lost %q", text)
				}
			}
			if reasoning, _ := wire.body["reasoning"].(map[string]any); reasoning["effort"] != "low" {
				t.Errorf("reasoning = %v; want low effort", reasoning)
			}
		})
	}
}

func TestRemoteAnthropic(t *testing.T) {
	t.Parallel()
	fixture, wantRaw := remoteFixture(t, "anthropic", "content_block_start", "content_block")
	var block struct{ Content string }
	if err := json.Unmarshal(wantRaw, &block); err != nil || block.Content == "" {
		t.Fatalf("fixture has no summary: %v", err)
	}
	for _, api := range []agentloop.Kind{agentloop.AnthropicMessages, agentloop.AzureAnthropic} {
		t.Run(string(api), func(t *testing.T) {
			in, sent := remoteStandIn(t, api, http.StatusOK, fixture)
			method := NewRemote()
			if ok, why := method.Available(in); !ok {
				t.Fatalf("Anthropic remote unavailable: %s", why)
			}
			res, err := method.Run(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(res.Raw, wantRaw) {
				t.Fatal("checkpoint did not preserve the native block byte for byte")
			}
			if len(res.WindowItems) != 1 || res.WindowItems[0].Role != event.RoleUser || res.WindowItems[0].Type != event.ItemMessage || len(res.WindowItems[0].Content) != 1 {
				t.Fatalf("expected one readable user message, got %+v", res.WindowItems)
			}
			if text := res.WindowItems[0].Content[0].Text; !strings.HasPrefix(text, "Context replaced.") ||
				!strings.Contains(text, "is a compaction summary") || strings.Contains(text, "handoff document") || !strings.Contains(text, block.Content) {
				t.Errorf("readable opening did not use the compaction lead-in and the provider's full summary")
			}
			want := event.ProviderRef{Provider: "gateway", API: string(api), ModelID: "configured-alias", ServedModel: "claude-sonnet-5", APIVersion: "route-version", Betas: []string{"compact-2026-09-04"}}
			want.ReplayScope = in.Model.ReplayScope()
			if api == agentloop.AzureAnthropic {
				// The Foundry SDK reports the configured canonical model for response metadata.
				want.ServedModel = "configured-alias"
			}
			if res.Provider == nil || !reflect.DeepEqual(*res.Provider, want) {
				t.Errorf("checkpoint provider = %+v; want %+v", res.Provider, want)
			}
			if u := res.Usage; u == nil || u.Input != 59 || u.Output != 366 || u.CacheRead != 2869 || u.CostUSD <= 0 || !u.Metered {
				t.Errorf("checkpoint usage = %+v; want the priced iteration from the fixture", u)
			}
			wire := sent(t)
			if !reflect.DeepEqual(wire.body["compaction"], map[string]any{"type": "summarize"}) || !strings.Contains(wire.betas, "compact-2026-09-04") {
				t.Errorf("compaction = %v; betas = %s", wire.body["compaction"], wire.betas)
			}
		})
	}
}

func TestRemoteFallsThrough(t *testing.T) {
	t.Parallel()
	fixture, _ := remoteFixture(t, "anthropic", "content_block_start", "content_block")
	var withoutBlock strings.Builder
	for frame := range strings.SplitSeq(fixture, "\n\n") {
		if !strings.HasPrefix(frame, "event: content_block_") {
			withoutBlock.WriteString(frame + "\n\n")
		}
	}
	for _, tc := range []struct {
		name, reply, want string
		status            int
	}{
		{"provider error", `{"type":"error","error":{"type":"invalid_request_error","message":"compaction refused"}}`, "400", 400},
		{"missing compaction block", withoutBlock.String(), "no compaction block", 200},
		{"wrong stop reason with valid block", strings.Replace(fixture, `"stop_reason":"compaction"`, `"stop_reason":"end_turn"`, 1), "end_turn", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, sent := remoteStandIn(t, agentloop.AnthropicMessages, tc.status, tc.reply)
			res, err := NewRemote().Run(t.Context(), in)
			if err == nil || !strings.Contains(err.Error(), tc.want) || res.Provider != nil || len(res.Raw) != 0 {
				t.Fatalf("Run error = %v, provider = %+v, raw length = %d; want error containing %q and no checkpoint candidate", err, res.Provider, len(res.Raw), tc.want)
			}
			if tc.status == 200 && (res.Usage == nil || res.Usage.Output != 366) {
				t.Errorf("fall-through lost the provider's usage: %+v", res.Usage)
			}
			sent(t)
		})
	}
}

func TestRemoteUnavailable(t *testing.T) {
	t.Parallel()
	own := &event.ProviderRef{Provider: "p", API: string(agentloop.OpenAIResponses), ModelID: "m1"}
	for _, tc := range []struct {
		name                  string
		api                   agentloop.Kind
		enabled               bool
		window, limit, normal int
		opening               *event.Checkpoint
		why                   string
	}{
		{"not enabled", agentloop.OpenAIResponses, false, 0, 32000, 4096, nil, "not enabled"},
		{"chat completions", agentloop.OpenAIChat, true, 0, 32000, 4096, nil, "openai-chat"},
		{"window too small", agentloop.AnthropicMessages, true, 1, 0, 4096, nil, "context window"},
		{"model output cap too low", agentloop.OpenAIResponses, true, 0, 19999, 32000, nil, "20000"},
		{"unknown model output cap", agentloop.OpenAIResponses, true, 0, 0, 4096, nil, "output limit is unknown"},
		{"exactly fits the window", agentloop.AnthropicMessages, true, 2, 0, 4096, nil, ""},
		{"exactly meets the minimum", agentloop.OpenAIResponses, true, 0, 20000, 4096, nil, ""},
		{"after this model's Responses compaction", agentloop.OpenAIResponses, true, 0, 20000, 4096,
			&event.Checkpoint{Method: event.MethodRemote, Provider: own}, "Responses compaction"},
		{"after a copied Responses opening", agentloop.OpenAIResponses, true, 0, 20000, 4096,
			&event.Checkpoint{Method: event.MethodOpen, OpensWith: event.MethodRemote, Provider: own}, "Responses compaction"},
		{"after another model's Responses compaction", agentloop.OpenAIResponses, true, 0, 20000, 4096,
			&event.Checkpoint{Method: event.MethodRemote, Provider: &event.ProviderRef{Provider: "p", API: string(agentloop.OpenAIResponses), ModelID: "m2"}}, ""},
		{"after another provider's Responses compaction", agentloop.OpenAIResponses, true, 0, 20000, 4096,
			&event.Checkpoint{Method: event.MethodRemote, Provider: &event.ProviderRef{Provider: "other", API: string(agentloop.OpenAIResponses), ModelID: "m1"}}, ""},
		{"after a remote checkpoint with no provider", agentloop.OpenAIResponses, true, 0, 20000, 4096,
			&event.Checkpoint{Method: event.MethodRemote}, ""},
		{"after an Anthropic compaction", agentloop.OpenAIResponses, true, 0, 20000, 4096,
			&event.Checkpoint{Method: event.MethodRemote, Provider: &event.ProviderRef{Provider: "p", API: string(agentloop.AnthropicMessages), ModelID: "m1"}}, ""},
		{"Anthropic after a Responses compaction", agentloop.AnthropicMessages, true, 0, 0, 4096,
			&event.Checkpoint{Method: event.MethodRemote, Provider: own}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := Input{Model: modelcall.Route{
				Route: agentdef.Route{Provider: "p", Model: "m1"},
				Model: agentloop.Model{ID: "m1", Endpoint: agentloop.Endpoint{Kind: tc.api}},
				Entry: agentdef.ModelEntry{RemoteCompaction: tc.enabled, ContextWindow: tc.window, OutputLimit: tc.limit}},
				Source: reqctx.Window{Checkpoint: tc.opening},
				Window: modelcall.Request{System: "12345678", OutputTokens: tc.normal}}
			ok, why := NewRemote().Available(in)
			if ok != (tc.why == "") || (ok && why != "") || !strings.Contains(why, tc.why) {
				t.Errorf("Available = %t, %q; want reason containing %q", ok, why, tc.why)
			}
		})
	}
}

func remoteFixture(t *testing.T, provider, kind, key string) (string, json.RawMessage) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "envoy", "agentloop", "testdata", "compaction-"+provider+".sse"))
	if err != nil {
		t.Fatal(err)
	}
	fixture := string(data)
	for line := range strings.SplitSeq(fixture, "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok || payload == "[DONE]" {
			continue
		}
		var chunk map[string]json.RawMessage
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			t.Fatal(err)
		}
		if string(chunk["type"]) == `"`+kind+`"` && len(chunk[key]) > 0 {
			return fixture, chunk[key]
		}
	}
	t.Fatalf("fixture %s has no %s %s", provider, kind, key)
	return "", nil
}

type remoteWire struct {
	body  map[string]any
	betas string
}

func remoteStandIn(t *testing.T, api agentloop.Kind, status int, reply string) (Input, func(*testing.T) remoteWire) {
	t.Helper()
	var mu sync.Mutex
	var wires []remoteWire
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var wire remoteWire
		if err := json.NewDecoder(r.Body).Decode(&wire.body); err != nil {
			t.Error(err)
			http.Error(w, "invalid request body", 400)
			return
		}
		wire.betas = strings.Join(r.Header.Values("anthropic-beta"), ",")
		mu.Lock()
		wires = append(wires, wire)
		mu.Unlock()
		if status == 200 {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, reply)
	})
	var server *httptest.Server
	if api == agentloop.AzureAnthropic {
		// Foundry accepts HTTP only on 127.0.0.1, ::1 or localhost.
		server = httptest.NewServer(handler)
	} else {
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatal(err)
		}
		server = &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
		server.Start()
	}
	t.Cleanup(server.Close)
	message := func(text string) []agentloop.Message {
		return []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: text}}}}
	}
	return Input{
		Model: modelcall.Route{Route: agentdef.Route{Provider: "gateway", Model: "configured-alias"}, APIVersion: "route-version",
			Entry: agentdef.ModelEntry{RemoteCompaction: true, ContextWindow: 100000},
			Model: agentloop.Model{ID: "configured-alias", Effort: "low", Price: agentloop.Price{Input: 1, Output: 2, CacheRead: 0.1},
				Endpoint: agentloop.Endpoint{Kind: api, BaseURL: server.URL, Token: func(context.Context) (string, error) { return "fixture-token", nil }}}},
		Window: modelcall.Request{System: "The system prompt", History: message("Covered history"), Input: message("Latest covered input"),
			ToolChoice: agentloop.ToolChoice{Type: agentloop.ToolChoiceNone}, OutputTokens: 4096, Time: 5 * time.Second,
			Tools: []agentloop.ToolSpec{{Name: "inventory", Description: "Read inventory", Schema: json.RawMessage(`{"type":"object","properties":{}}`)}}},
		Models: agentloop.Call,
		Estimate: func(name Name, res Result) (int, error) {
			if name != "remote" || res.Provider == nil || len(res.Raw) == 0 || len(res.WindowItems) == 0 {
				return 0, fmt.Errorf("estimator received an incomplete %s checkpoint", name)
			}
			return 37, nil
		},
	}, func(t *testing.T) remoteWire {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(wires) != 1 {
			t.Fatalf("compaction sent %d HTTP requests; want one", len(wires))
		}
		return wires[0]
	}
}
