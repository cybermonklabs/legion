//go:build e2e

package claudelaunch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	r1IdlePeerVariable  = "LEGION_R1_IDLE_PEER"
	r1IdleTraceVariable = "LEGION_R1_IDLE_MCP_TRACE"
)

func TestR1ClaudeHeldMCPPeer(t *testing.T) {
	peer := os.Getenv(r1IdlePeerVariable)
	if peer == "" {
		return
	}
	trace, err := os.OpenFile(os.Getenv(r1IdleTraceVariable), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := json.NewEncoder(trace).Encode(map[string]string{
		IdleTimeoutVariable: os.Getenv(IdleTimeoutVariable),
		"MCP_TOOL_TIMEOUT":  os.Getenv("MCP_TOOL_TIMEOUT"),
	}); err != nil {
		os.Exit(2)
	}
	writer := json.NewEncoder(os.Stdout)
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		if _, err := fmt.Fprintln(trace, scanner.Text()); err != nil {
			os.Exit(2)
		}
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil || len(request.ID) == 0 {
			continue
		}
		var result any
		switch request.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "r1-held-peer", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "hold", "description": "Wait for the local HTTP peer to answer", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}}}}
		case "tools/call":
			response, err := http.Get(peer + "/held")
			if err != nil {
				os.Exit(2)
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				os.Exit(2)
			}
			result = map[string]any{"content": []any{map[string]string{"type": "text", "text": string(body)}}}
		default:
			result = map[string]any{}
		}
		if err := writer.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result}); err != nil {
			os.Exit(2)
		}
	}
	_ = trace.Close()
	os.Exit(0)
}

type r1IdleModelCall struct {
	id, name string
	input    map[string]any
}

func r1IdleModelAnswer(w http.ResponseWriter, id, model string, call *r1IdleModelCall) {
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(name string, data any) {
		encoded, _ := json.Marshal(data)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, encoded)
	}
	event("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": id, "type": "message", "role": "assistant", "model": model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}}})
	stop := "end_turn"
	if call != nil {
		stop = "tool_use"
		input, _ := json.Marshal(call.input)
		event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": call.id, "name": call.name, "input": map[string]any{}}})
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]string{"type": "input_json_delta", "partial_json": string(input)}})
	} else {
		event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]string{"type": "text", "text": ""}})
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]string{"type": "text_delta", "text": "The held call returned."}})
	}
	event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 1}})
	event("message_stop", map[string]string{"type": "message_stop"})
}

func TestClaudeDaemonWaitSurvivesMCPIdleBound(t *testing.T) {
	claude := testbin.Claude(t)
	t.Setenv("CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT", "500")
	for _, row := range []struct {
		name    string
		idle    string
		overall string
		cut     bool
	}{
		{"short idle control", "500", "", true},
		{"generated launch environment", "", "", false},
		{"explicit overall timeout", "", "500", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const completed = "r1-held-call-finished"
			held := make(chan struct{}, 1)
			result := make(chan map[string]any, 1)
			var responses atomic.Uint64
			var traceMu sync.Mutex
			var requests bytes.Buffer
			record := func(format string, values ...any) {
				traceMu.Lock()
				defer traceMu.Unlock()
				_, _ = fmt.Fprintf(&requests, format+"\n", values...)
			}
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				record("%s %s", request.Method, request.URL.Path)
				if request.URL.Path == "/held" {
					held <- struct{}{}
					select {
					// The pinned CLI checks idle expiry every 30 seconds, even for a 500 ms setting.
					case <-time.After(35 * time.Second):
						_, _ = io.WriteString(w, completed)
					case <-request.Context().Done():
					}
					return
				}
				if strings.HasSuffix(request.URL.Path, "/count_tokens") {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"input_tokens":1}`)
					return
				}
				if !strings.HasSuffix(request.URL.Path, "/v1/messages") {
					http.NotFound(w, request)
					return
				}
				payload, err := io.ReadAll(request.Body)
				if err != nil {
					record("read model request: %v", err)
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				record("model request: %s", payload)
				var body struct {
					Model string `json:"model"`
					Tools []struct {
						Name string `json:"name"`
					} `json:"tools"`
					Messages []struct {
						Content json.RawMessage `json:"content"`
					} `json:"messages"`
				}
				if err := json.Unmarshal(payload, &body); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				var answer map[string]any
				var text strings.Builder
				var searchAnswer map[string]any
				for _, message := range body.Messages {
					var blocks []map[string]any
					if json.Unmarshal(message.Content, &blocks) != nil {
						var content string
						if json.Unmarshal(message.Content, &content) == nil {
							text.WriteString(content)
							text.WriteByte('\n')
						}
						continue
					}
					for _, block := range blocks {
						if block["type"] == "tool_result" && block["tool_use_id"] == "r1_hold_call" {
							answer = block
						}
						if block["type"] == "tool_result" && block["tool_use_id"] == "r1_hold_search" {
							searchAnswer = block
						}
						if block["type"] == "text" {
							content, _ := block["text"].(string)
							text.WriteString(content)
							text.WriteByte('\n')
						}
					}
				}
				var call *r1IdleModelCall
				if answer != nil {
					select {
					case result <- answer:
					default:
					}
				} else {
					offered, searchable := false, false
					for _, tool := range body.Tools {
						offered = offered || tool.Name == "mcp__legion__hold"
						searchable = searchable || tool.Name == "ToolSearch"
					}
					if offered {
						call = &r1IdleModelCall{id: "r1_hold_call", name: "mcp__legion__hold", input: map[string]any{}}
					} else if searchAnswer != nil {
						record("ToolSearch returned %v, but the next request still lacks the held tool", searchAnswer)
						http.Error(w, "ToolSearch did not load the held MCP tool", http.StatusBadRequest)
						return
					} else {
						_, listed, found := strings.Cut(text.String(), "The following deferred tools are now available via ToolSearch.")
						_, listed, _ = strings.Cut(listed, "\n")
						deferred := false
						if found && searchable {
							for line := range strings.SplitSeq(listed, "\n") {
								name := strings.TrimSpace(line)
								if name == "" {
									break
								}
								deferred = deferred || name == "mcp__legion__hold"
							}
						}
						if !deferred {
							record("the request offers neither the held MCP tool nor its deferred ToolSearch entry")
							http.Error(w, "the held MCP tool is unavailable", http.StatusBadRequest)
							return
						}
						// Claude validates a deferred call only after ToolSearch loads its schema.
						call = &r1IdleModelCall{id: "r1_hold_search", name: "ToolSearch", input: map[string]any{"query": "select:mcp__legion__hold"}}
					}
				}
				r1IdleModelAnswer(w, fmt.Sprintf("msg_r1_%d", responses.Add(1)), body.Model, call)
				if call != nil {
					record("model calls %s as %s", call.name, call.id)
				}
			}))
			t.Cleanup(peer.Close)
			dir := t.TempDir()
			home, configDir := filepath.Join(dir, "home"), filepath.Join(dir, "claude")
			for _, path := range []string{home, configDir} {
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			mcpTrace := filepath.Join(dir, "mcp-requests.jsonl")
			mcp, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"legion": map[string]any{"type": "stdio", "command": binary, "args": []string{"-test.run=^TestR1ClaudeHeldMCPPeer$"}, "env": map[string]string{r1IdlePeerVariable: peer.URL, r1IdleTraceVariable: mcpTrace}}}})
			if err != nil {
				t.Fatal(err)
			}
			mcpFile := filepath.Join(dir, "mcp.json")
			if err := os.WriteFile(mcpFile, mcp, 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, 45*time.Second, 5*time.Second))
			defer cancel()
			cmd := exec.CommandContext(ctx, claude, "-p", "Run the held MCP call once.", "--output-format", "stream-json", "--verbose", "--permission-mode", "bypassPermissions", "--strict-mcp-config", "--mcp-config", mcpFile, "--session-id", NewSessionID())
			cmd.WaitDelay = time.Second
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + dir, "XDG_CACHE_HOME=" + filepath.Join(dir, "cache"), "ANTHROPIC_BASE_URL=" + peer.URL, "ANTHROPIC_MODEL=claude-model", "DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT=500"}
			const keyVariable = "ANTHROPIC_API_KEY"
			cmd.Env = append(cmd.Env, keyVariable+"=a-literal-value-no-endpoint-checks")
			cmd.Env = append(cmd.Env, Environment(configDir, 309*time.Minute)...)
			if row.idle != "" {
				cmd.Env = append(cmd.Env, "CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT="+row.idle)
			}
			if row.overall != "" {
				cmd.Env = append(cmd.Env, "MCP_TOOL_TIMEOUT="+row.overall)
			}
			var output bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &output
			fail := func(format string, values ...any) {
				traceMu.Lock()
				modelTrace := requests.String()
				traceMu.Unlock()
				protocol, traceErr := os.ReadFile(mcpTrace)
				t.Fatalf("%s\nClaude output:\n%s\nHTTP/model trace:\n%s\nMCP requests (read error: %v):\n%s",
					fmt.Sprintf(format, values...), &output, modelTrace, traceErr, protocol)
			}
			if err := cmd.Run(); err != nil {
				fail("Claude Code exited: %v (context: %v)", err, ctx.Err())
			}
			// Once the CLI exits, neither observation can be supplied by a later model turn.
			select {
			case <-held:
			default:
				fail("Claude Code exited without invoking the held stdio MCP tool")
			}
			var answer map[string]any
			select {
			case answer = <-result:
			default:
				fail("Claude Code exited without sending the held tool's result to the model")
			}
			encoded, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			protocol, err := os.ReadFile(mcpTrace)
			if err != nil {
				fail("read the real MCP child's environment: %v", err)
			}
			environment, _, _ := bytes.Cut(protocol, []byte{'\n'})
			t.Logf("MCP child environment: %s; held tool result: %s", environment, encoded)
			failed, _ := answer["is_error"].(bool)
			finished := strings.Contains(string(encoded), completed)
			if row.cut && (!failed || finished) {
				fail("the explicit timeout did not cut the held call: %s", encoded)
			}
			if !row.cut && (failed || !finished) {
				fail("generated launch environment did not preserve the held call: %s", encoded)
			}
		})
	}
}
