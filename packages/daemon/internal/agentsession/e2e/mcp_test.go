package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient/testserver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *rig) mcpConfig(stdioTools string, remote map[string]any) string {
	return r.mcpConfigAt(binary(r.t, "mcptestserver"), stdioTools, remote)
}

func (r *rig) mcpConfigAt(command, stdioTools string, remote map[string]any) string {
	record := filepath.Join(r.workDir, "mcp-stdio.jsonl")
	servers := map[string]any{"stdio": map[string]any{"command": command, "args": []string{"--record", record, "--tools", stdioTools}}}
	if remote != nil {
		servers["http"] = remote
	}
	raw, err := json.Marshal(map[string]any{"harness": map[string]any{"extensions": map[string]any{"mcp_servers": servers}}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.harnessConfig = r.file("mcp.yaml", string(raw))
	return record
}

func (r *rig) mcpHTTP(tools ...testserver.Tool) (*testserver.Server, string, string) {
	record := filepath.Join(r.dir, "mcp-http.jsonl")
	srv, err := testserver.New(nil, tools...).Record(record)
	if err != nil {
		r.t.Fatal(err)
	}
	l := httptest.NewServer(srv.RequireBearer("fixture-bearer"))
	r.t.Cleanup(l.Close)
	return srv, l.URL, record
}

func (r *rig) mcpBearer(url string) map[string]any {
	return map[string]any{"type": "http", "url": url, "auth": "bearer_file", "bearerTokenFile": r.file("mcp-token", "fixture-bearer\n")}
}

func mcpLines(t *testing.T, path, kind string) []testserver.Line {
	t.Helper()
	lines, err := testserver.ReadRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(lines, func(l testserver.Line) bool { return l.Kind != kind })
}

func mcpWireResult(t *testing.T, path, call string) []byte {
	t.Helper()
	calls := mcpLines(t, path, testserver.KindCall)
	i := slices.IndexFunc(calls, func(l testserver.Line) bool { return l.Meta[legionacp.KeyToolCallID] == call })
	if i < 0 {
		t.Fatalf("the server has no call record for %s", call)
	}
	return testwait.Until(t, "the MCP response for "+call, func() ([]byte, bool) {
		for _, line := range mcpLines(t, path, testserver.KindResponse) {
			if bytes.Equal(line.ID, calls[i].ID) {
				return line.Result, true
			}
		}
		return nil, false
	})
}

func modelTools(t *testing.T, req modelRequest) (json.RawMessage, []string) {
	t.Helper()
	var head struct{ Tools json.RawMessage }
	if err := json.Unmarshal(req.Request, &head); err != nil {
		t.Fatal(err)
	}
	var tools []struct{ Name string }
	if err := json.Unmarshal(head.Tools, &tools); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, t := range tools {
		names = append(names, t.Name)
	}
	return head.Tools, names
}

func mcpRequests(t *testing.T, r *rig, rule string, want int) []modelRequest {
	t.Helper()
	got := r.model.forRule(t, rule)
	if len(got) != want {
		t.Fatalf("model saw %d %s requests, want %d", len(got), rule, want)
	}
	return got
}

func (r *rig) mcpSession(c *client, cwd string, servers ...acp.McpServer) (uuid.UUID, error) {
	req := acp.NewSessionRequest{Cwd: cwd, McpServers: servers}
	if err := req.Meta.Set(legionacp.KeyAgent, "worker"); err != nil {
		return uuid.Nil, err
	}
	if cwd == "" {
		// ACP requires a CWD even when the Legion workspace extension explicitly provides none.
		req.Cwd = r.workDir
		if err := req.Meta.Set(legionacp.KeyWorkspace, json.RawMessage("null")); err != nil {
			return uuid.Nil, err
		}
	}
	result, err := c.conn.NewSession(c.ctx, req)
	if err != nil {
		return uuid.Nil, err
	}
	return uuid.Parse(string(result.SessionId))
}

func openMCP(t *testing.T, r *rig, c *client, cwd string, servers ...acp.McpServer) uuid.UUID {
	t.Helper()
	id, err := r.mcpSession(c, cwd, servers...)
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.sessions = append(r.sessions, id)
	r.mu.Unlock()
	return id
}

func TestMCPToolsInSession(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		_, url, remote := r.mcpHTTP(testserver.Echo)
		stdio := filepath.Join(r.workDir, "mcp-stdio.jsonl")
		bundlePath := r.mkdir("mcp-bundle/.claude-plugin")
		r.file("mcp-bundle/.claude-plugin/plugin.json", hookJSON(t, map[string]any{
			"name": "mcp-bundle",
			"mcpServers": map[string]any{
				"stdio": map[string]any{"command": binary(t, "mcptestserver"), "args": []string{"--record", stdio, "--tools", "echo"}},
				"http":  r.mcpBearer(url),
			},
		}))
		r.hookConfig(hookGroups{}, fmt.Sprintf("    bundles: [%q]\n", filepath.Dir(bundlePath)))
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		c.prompt(sid, "e2e-mcp-echo", "").wait(t, 15*time.Second)
		requests := mcpRequests(t, r, "mcp-echo", 2)
		_, names := modelTools(t, requests[0])
		names = slices.DeleteFunc(names, func(n string) bool { return !strings.HasPrefix(n, "mcp__") })
		if !slices.Equal(names, []string{"mcp__http__echo", "mcp__stdio__echo"}) {
			t.Fatalf("first request MCP tools = %v", names)
		}
		evs := r.events(sid)
		for name, record := range map[string]string{"stdio": stdio, "http": remote} {
			call := mcpPlan(t, evs, "mcp__"+name+"__echo")
			if got := r.shownResult(t, "mcp-echo", call); got.isError || got.text != name+"-answer" {
				t.Fatalf("%s model result: %+v", name, got)
			}
			ev, _, ok := resultOf(t, evs, call)
			wire := mcpWireResult(t, record, call)
			if !ok || !bytes.Equal(ev.Raw, wire) {
				t.Fatalf("%s result raw=%q, wire=%q", name, ev.Raw, wire)
			}
		}
		opened := ofKind(evs, event.KindCheckpoint)
		if len(opened) != 1 {
			t.Fatalf("open checkpoints=%d", len(opened))
		}
		head := decode[event.Checkpoint](t, opened[0]).WindowHead
		if head == nil {
			t.Fatal("opening checkpoint did not record the request head")
		}
		for _, tool := range head.Tools {
			if strings.HasPrefix(tool.Name, "mcp__") && (tool.MCP == nil || tool.MCP.Source != "bundle:mcp-bundle") {
				t.Fatalf("MCP tool %s did not retain its installed bundle source: %+v", tool.Name, tool.MCP)
			}
		}
		ss := head.MCPServers
		if len(ss) != 2 || ss[0].Server != "http" || ss[0].Placement != "driver" || ss[1].Server != "stdio" || ss[1].Placement != "executor" || ss[0].Protocol == "" || ss[1].Protocol == "" || ss[0].Status != "ok" || ss[1].Status != "ok" {
			t.Fatalf("open MCP server statuses: %+v", ss)
		}
	})
}

func mcpPlan(t *testing.T, evs []event.Event, name string) string {
	t.Helper()
	for _, ev := range ofKind(evs, event.KindToolPlanned) {
		if p := decode[event.ToolPlanned](t, ev); p.Name == name {
			return p.CallID
		}
	}
	t.Fatalf("no planned %s", name)
	return ""
}

func TestMCPPlacement(t *testing.T) {
	r := newRig(t, apart)
	r.debugExecutor = true
	_, url, remote := r.mcpHTTP(testserver.Echo)
	stdio := r.mcpConfig("echo", r.mcpBearer(url))
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	c.prompt(sid, "e2e-mcp-echo", "").wait(t, 15*time.Second)
	log, err := os.ReadFile(r.proc("executor").log)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(log), "\n") {
		if strings.Contains(line, "executor MCP ") && strings.Contains(line, "http") {
			t.Fatalf("executor received the driver's HTTP server: %s", line)
		}
	}
	for _, command := range []string{"executor MCP ListTools", "executor MCP Run"} {
		if !bytes.Contains(log, []byte(command)) {
			t.Fatalf("did not observe %s in the executor log", command)
		}
	}
	sid = openMCP(t, r, c, "")
	c.prompt(sid, "e2e-mcp-stdio", "").wait(t, 15*time.Second)
	lines := mcpLines(t, stdio, testserver.KindStarted)
	if len(lines) != 2 || lines[0].PPID != r.proc("executor").pid() || lines[1].PPID != r.proc("driver").pid() {
		t.Fatalf("MCP process parents: %+v", lines)
	}
	if got := mcpLines(t, remote, testserver.KindCall); len(got) != 1 {
		t.Fatalf("HTTP MCP calls: %+v", got)
	}
	t.Run("explicit_driver_placement", func(t *testing.T) {
		r := newRig(t, apart)
		record := filepath.Join(r.dir, "driver-mcp.jsonl")
		r.harnessConfig = r.file("mcp.yaml", fmt.Sprintf(`harness:
  extensions:
    mcp_servers:
      stdio:
        command: %q
        args: ["--record", %q, "--tools", "echo"]
        legionPlacement: driver
`, binary(t, "mcptestserver"), record))
		r.start("executor")
		driver := r.spawnCommand("driver", r.dir, r.args("driver"))
		r.start("gateway")
		c := r.dial()
		withWorkspace := r.session(c)
		withoutWorkspace := openMCP(t, r, c, "")
		for _, sid := range []uuid.UUID{withWorkspace, withoutWorkspace} {
			c.prompt(sid, "e2e-mcp-stdio", "").wait(t, 15*time.Second)
		}
		starts := mcpLines(t, record, testserver.KindStarted)
		if len(starts) != 1 || starts[0].PPID != driver.pid() || starts[0].Cwd != r.dir {
			t.Fatalf("the explicitly driver-placed MCP server must share one process in the driver's working directory: %+v", starts)
		}
		calls := mcpLines(t, record, testserver.KindCall)
		for _, sid := range []uuid.UUID{withWorkspace, withoutWorkspace} {
			if !slices.ContainsFunc(calls, func(l testserver.Line) bool { return l.Meta[legionacp.KeySessionID] == sid.String() }) {
				t.Fatalf("the driver-placed MCP server did not serve %s", sid)
			}
		}
	})
}

func TestMCPDefinitionEndsTurn(t *testing.T) {
	r := newRig(t, together)
	r.mcpConfig("echo", nil)
	r.file("agents/worker.md", "---\nname: worker\nmodel: mock/mock-model\nends_turn: [BASH, 'mcp__stdio__*']\n---\nRun the scenario.\n")
	r.startAll()
	c := r.dial()
	for _, tc := range []struct{ rule, tool string }{{"mcp-stdio", "mcp__stdio__echo"}, {"tools", "bash"}} {
		t.Run(tc.rule, func(t *testing.T) {
			sid := r.session(c)
			c.prompt(sid, "e2e-"+tc.rule, "").wait(t, 15*time.Second)
			evs := r.events(sid)
			call := mcpPlan(t, evs, tc.tool)
			_, result, ok := resultOf(t, evs, call)
			end := r.waitTurnEnd(sid, 1)
			if !ok || result.Status != event.StatusOK || end.Code != event.CodeDone || end.EndedBy != call {
				t.Fatalf("tool %s did not end the turn after its result: status=%s code=%s ended_by=%s", tc.tool, result.Status, end.Code, end.EndedBy)
			}
			mcpRequests(t, r, tc.rule, 1)
		})
	}
}

func TestToolInputStreamsLive(t *testing.T) {
	const tool = "mcp__stdio__echo"
	for _, scenario := range []string{"complete", "malformed", "cut"} {
		t.Run(scenario, func(t *testing.T) {
			var requests atomic.Int32
			release := make(chan struct{})
			var once sync.Once
			finish := func() { once.Do(func() { close(release) }) }
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != "POST" || req.URL.Path != "/v1/messages" {
					http.NotFound(w, req)
					return
				}
				if n := requests.Add(1); n != 1 {
					if scenario == "malformed" && n == 2 {
						var body struct{ Messages []json.RawMessage }
						if err := json.NewDecoder(req.Body).Decode(&body); err != nil || !slices.ContainsFunc(body.Messages, func(m json.RawMessage) bool {
							return bytes.Contains(m, []byte(`"tool_result"`)) && bytes.Contains(m, []byte("invalid JSON input for tool"))
						}) {
							t.Errorf("the model did not receive a tool result explaining invalid arguments: %v", err)
						}
						http.Error(w, "fixture stops after invalid-arguments feedback", http.StatusBadRequest)
						return
					}
					http.Error(w, "unexpected follow-up model call", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				emit := func(kind, data string) {
					fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data)
					w.(http.Flusher).Flush()
				}
				delta := func(fragment string) {
					raw, _ := json.Marshal(fragment)
					emit("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%s}}`, raw))
				}
				emit("message_start", `{"type":"message_start","message":{"id":"msg_draft","type":"message","role":"assistant","model":"mock-model","content":[],"stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}`)
				emit("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_draft","name":"`+tool+`","input":{}}}`)
				delta(`{"text":"first`)
				delta(` and second`)
				select {
				case <-release:
				case <-req.Context().Done():
					return
				}
				if scenario == "cut" {
					return
				}
				if scenario == "malformed" {
					delta(`", "bad": @}`)
				} else {
					delta(`"}`)
				}
				emit("content_block_stop", `{"type":"content_block_stop","index":0}`)
				emit("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":12}}`)
				emit("message_stop", `{"type":"message_stop"}`)
			}))
			defer upstream.Close()
			defer finish()
			r := newConfiguredRig(t, together, rigOptions{wrapModel: func(string) string { return upstream.URL }})
			record := r.mcpConfig("echo", nil)
			r.file("agents/worker.md", "---\nname: worker\nmodel: mock/mock-model\ntools: ["+tool+"]\nends_turn: ["+tool+"]\n---\nDraft and submit once.\n")
			r.startAll()
			c := r.dial()
			sid := openMCP(t, r, c, "")
			p := c.prompt(sid, "Draft the submission", "")
			var callID acp.ToolCallId
			testwait.WithinPolling(t, 6*time.Second, testwait.Poll, "two successive live ACP draft snapshots before the provider completes", func() bool {
				var first acp.ToolCallId
				for _, n := range c.sessionUpdates(sid) {
					u := n.Update.ToolCallUpdate
					if u == nil {
						continue
					}
					raw, ok := u.RawInput.Value()
					if !ok {
						continue
					}
					title, _ := u.Title.Value()
					name, _ := u.Name.Value()
					if title != tool || name != tool || !u.Status.IsUnset() {
						t.Fatalf("draft tool identification = %q, %q, %v; want %s with no status", title, name, u.Status, tool)
					}
					var args struct{ Text string }
					if err := json.Unmarshal(raw, &args); err != nil {
						t.Fatalf("invalid ACP rawInput %q: %v", raw, err)
					}
					if len(n.Meta[legionacp.KeyDelta]) == 0 || len(n.Meta[legionacp.KeySeq]) != 0 {
						t.Fatalf("draft has wrong delivery metadata: %v", n.Meta)
					}
					if args.Text == "first" {
						first = u.ToolCallId
					}
					if args.Text == "first and second" && first != "" && u.ToolCallId == first {
						callID = first
						return true
					}
				}
				return false
			})
			t.Logf("ACP call %s streamed %q then %q while upstream was held open", callID, "first", "first and second")
			for _, ev := range r.events(sid) {
				if ev.Kind == event.KindModelReply || ev.Kind == event.KindToolPlanned {
					t.Fatalf("%s was committed before the upstream finished", ev.Kind)
				}
			}
			finish()
			end := p.wait(t, 15*time.Second)
			if scenario == "complete" {
				committed := r.waitTurnEnd(sid, 1)
				if end.Code != string(event.CodeDone) || committed.EndedBy != string(callID) {
					t.Fatalf("ends_turn on call %s did not end the turn: %+v", callID, committed)
				}
				calls := mcpLines(t, record, testserver.KindCall)
				if len(calls) != 1 {
					t.Fatalf("MCP server ran %d calls, want 1", len(calls))
				}
			} else if end.Code != string(event.CodeProviderError) || len(ofKind(r.events(sid), event.KindToolStarted)) != 0 {
				t.Fatalf("%s arguments were treated as complete: %+v", scenario, end)
			}
			wantRequests := int32(1)
			if scenario == "malformed" {
				wantRequests++ // The model can correct an invalid call after receiving the error.
			}
			if got := requests.Load(); got != wantRequests {
				t.Fatalf("upstream got %d model calls, want %d", got, wantRequests)
			}
			loaded := r.dial()
			loaded.load(t, sid, r.workDir)
			if scenario == "complete" {
				testwait.WithinPolling(t, 4*time.Second, testwait.Poll, "session/load replays the committed tool result", func() bool {
					return slices.Contains(loaded.toolUpdates(sid)[string(callID)], string(acp.ToolCallStatusCompleted))
				})
			}
			for _, n := range loaded.sessionUpdates(sid) {
				if u := n.Update.ToolCallUpdate; u != nil && len(n.Meta[legionacp.KeyDelta]) != 0 {
					t.Fatalf("session/load replayed draft for %s", u.ToolCallId)
				}
			}
		})
	}
}

func TestMCPMeta(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		record := r.mcpConfig("echo", nil)
		r.startAll()
		c := r.dial()
		root := r.session(c)
		c.prompt(root, "e2e-mcp-stdio", "").wait(t, 15*time.Second)
		c.prompt(root, "e2e-mcp-task", "").wait(t, 15*time.Second)
		child := r.child(root)
		r.waitTurnEnd(child, 1)
		lines := mcpLines(t, record, testserver.KindCall)
		for _, sid := range []uuid.UUID{root, child} {
			call := mcpPlan(t, r.events(sid), "mcp__stdio__echo")
			i := slices.IndexFunc(lines, func(l testserver.Line) bool { return l.Meta[legionacp.KeySessionID] == sid.String() })
			if i < 0 {
				t.Fatalf("calls omit session %s: %+v", sid, lines)
			}
			meta := lines[i].Meta
			if meta[legionacp.KeyRootSessionID] != root.String() || meta[legionacp.KeyToolCallID] != call || meta[legionacp.KeySubagent] != (sid == child) || meta[legionacp.KeyAgent] != "worker" {
				t.Fatalf("wrong MCP call identity: %+v", meta)
			}
			if traceparent, _ := meta["traceparent"].(string); len(traceparent) != 55 || !strings.HasPrefix(traceparent, "00-") {
				t.Fatalf("MCP call has no W3C trace context: %q", traceparent)
			}
			if parent, exists := meta[legionacp.KeyParentSessionID]; (sid == child && parent != root.String()) || (sid == root && exists) {
				t.Fatalf("wrong parent in MCP call identity: %+v", meta)
			}
		}
	})
}

func TestMCPToolListAtWindowBoundary(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.mcpConfig("add_tool", nil)
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		c.prompt(sid, "e2e-mcp-add", "").wait(t, 15*time.Second)
		reqs := mcpRequests(t, r, "mcp-add", 2)
		first, names := modelTools(t, reqs[0])
		second, _ := modelTools(t, reqs[1])
		if !slices.Contains(names, "mcp__stdio__add_tool") {
			t.Fatal("the first window omitted add_tool")
		}
		if !bytes.Equal(first, second) {
			t.Fatal("the tool list changed inside the same window")
		}
		actorCall[json.RawMessage](t, c, legionacp.MethodCompact, legionacp.CompactParams{SessionID: sid.String(), Method: "new_window"})
		ck := r.waitEvent(sid, "a new checkpoint", event.KindCheckpoint, func(e event.Event) bool { return decode[event.Checkpoint](t, e).Method != event.MethodOpen })
		h := decode[event.Checkpoint](t, ck).WindowHead
		if h == nil || !slices.ContainsFunc(h.Tools, func(s event.ToolSpec) bool { return s.Name == "mcp__stdio__extra" }) {
			t.Fatalf("the new window does not offer extra: %+v", h)
		}
		c.prompt(sid, "e2e-mcp-stdio", "").wait(t, 15*time.Second)
		requests := r.model.requests(t)
		_, names = modelTools(t, requests[len(requests)-1])
		if !slices.Contains(names, "mcp__stdio__extra") {
			t.Fatal("next request does not offer extra")
		}
	})
}

func TestDefinitionReloadPublishesItsOwnAuthority(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		testDefinitionReload(t, m)
	})
}

func TestDefinitionReloadRecoveryKeepsHookHistory(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.driverArgs = append(r.driverArgs, "--compact-at", "3000")
		server := binary(t, "mcptestserver")
		first := filepath.Join(r.workDir, "blocked-mcp.jsonl")
		second := filepath.Join(r.workDir, "restarted-mcp.jsonl")
		definition := func(label, record, tools string) string {
			return fmt.Sprintf(`---
model: mock/mock-model
compaction: [new_window]
tools: %s
hooks: {PostToolUse: [{hooks: [{type: command, command: %q, args: ["context", %q]}]}]}
mcpServers: {stdio: {command: %q, args: ["--record", %q, "--tools", "block,echo"]}}
---
Use the configured tool.
`, tools, binary(t, "hookfixture"), label, server, record)
		}
		path := r.file("agents/worker.md", definition("first-authority", first, `["bash", "mcp__stdio__*"]`))
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		c.prompt(sid, "e2e-mcp-block-stdio", "")
		start := waitForBlockedMCP(t, first)
		epoch := r.auditHead(sid).Epoch
		revision := definition("second-authority", second, `["read", "mcp__stdio__*"]`)
		if err := os.WriteFile(path, []byte(revision), 0o600); err != nil {
			t.Fatal(err)
		}
		// Keep the joined input unanswered. The automatic checkpoint needs to
		// leave the pre-switch result and its hook fact in the replay tail.
		c.prompt(sid, "e2e-mcp-stdio joined-input "+strings.Repeat("added input ", 2000), "")
		r.waitEvent(sid, "the large joined input to commit", event.KindInput, func(ev event.Event) bool {
			return bytes.Contains(ev.Body, []byte("joined-input"))
		})
		wait, release := r.holdAuditEvent(sid, event.KindCheckpoint, "")
		releaseMCP(t, start)
		wait()
		r.kill9(r.driverRole())
		release()
		checkpoint := r.waitEvent(sid, "the automatic switch to commit before recovery", event.KindCheckpoint, func(e event.Event) bool {
			return decode[event.Checkpoint](t, e).Definition != nil && decode[event.Checkpoint](t, e).Method != event.MethodOpen
		})
		result := r.waitEvent(sid, "the pre-switch tool result", event.KindToolResult, nil)
		if checkpoint.Epoch != epoch || decode[event.Checkpoint](t, checkpoint).CoversToSeq >= result.Seq || result.Seq >= checkpoint.Seq {
			t.Fatalf("the killed lease did not leave the earlier result in the replay tail: checkpoint=%+v result=%d", checkpoint, result.Seq)
		}
		digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(revision)))
		if cp := decode[event.Checkpoint](t, checkpoint); cp.Definition.Digest != digest || r.auditHead(sid).DefinitionDigest != digest {
			t.Fatalf("recovery checkpoint did not publish revision %s: %+v", digest, cp.Definition)
		}
		for _, ev := range r.events(sid) {
			if ev.Seq > checkpoint.Seq && (ev.Kind == event.KindModelReply || ev.Kind == event.KindTurnEnded) {
				t.Fatalf("a newer replay boundary committed before the restart: %+v", ev)
			}
		}
		r.start(r.driverRole())
		r.waitTurnEnd(sid, 1)
		facts := ofKind(r.events(sid), event.KindHookRan)
		callID := decode[event.ToolResult](t, result).CallID
		if len(facts) == 0 {
			t.Fatal("the old tool result has no hook fact")
		}
		old := decode[event.HookRan](t, facts[0])
		if facts[0].Seq <= result.Seq || facts[0].Seq >= checkpoint.Seq ||
			old.CallID != callID || old.Event != "PostToolUse" || old.Context != "first-authority" {
			t.Fatalf("the tool result has the wrong pre-switch hook fact: %+v", old)
		}
		for _, ev := range facts[1:] {
			if replay := decode[event.HookRan](t, ev); replay.CallID == callID && replay.Event == "PostToolUse" {
				t.Fatalf("recovery replayed a settled hook in %s: %+v", t.Name(), replay)
			}
		}
		if len(facts) != 2 || facts[1].Seq <= checkpoint.Seq || facts[1].Epoch <= checkpoint.Epoch {
			t.Fatalf("expected one new hook fact from the recovered driver, got %+v", facts[1:])
		}
		if next := decode[event.HookRan](t, facts[1]); next.Subject != "mcp__stdio__echo" ||
			next.Context != "second-authority" || next.Placement != event.PlacementExecutor {
			t.Fatalf("the recovered driver did not use the executor hook with the new authority: %+v", next)
		}
		_, names := modelTools(t, mcpRequests(t, r, "mcp-stdio", 1)[0])
		if slices.Contains(names, "bash") || !slices.Contains(names, "read") || !slices.Contains(names, "mcp__stdio__echo") {
			t.Errorf("recovered window did not narrow its tools: %v", names)
		}
		if old, new := len(mcpLines(t, first, testserver.KindCall)), len(mcpLines(t, second, testserver.KindCall)); old != 1 || new != 1 {
			t.Errorf("first MCP server got %d calls; second got %d; want one each", old, new)
		}
	})
}

func testDefinitionReload(t *testing.T, m mode) {
	t.Helper()
	r := newRig(t, m)
	r.noAutoCompaction = true
	first := filepath.Join(r.workDir, "first-mcp.jsonl")
	second := filepath.Join(r.workDir, "second-mcp.jsonl")
	server := binary(t, "mcptestserver")
	enable := filepath.Join(r.workDir, "gate-enable")
	ready := filepath.Join(r.workDir, "gate-ready")
	release := filepath.Join(r.workDir, "gate-release")
	standIn := r.file("work/mcp-discovery-gate.sh", fmt.Sprintf(`#!/bin/sh
if [ -f %q ]; then
  : > %q
  while [ ! -f %q ]; do sleep .02; done
fi
exec %q "$@"
`, enable, ready, release, server))
	if err := os.Chmod(standIn, 0o700); err != nil {
		t.Fatal(err)
	}
	define := func(context, command, record, tools string) []byte {
		return fmt.Appendf(nil, `---
model: mock/mock-model
tools: %s
hooks: {PostToolUse: [{hooks: [{type: command, command: %q, args: ["context", %q]}]}]}
mcpServers: {stdio: {command: %q, args: ["--record", %q, "--tools", "block,echo"]}}
---
Use the configured tool.
`, tools, binary(t, "hookfixture"), context, command, record)
	}
	path := r.file("agents/worker.md", string(define("first-authority", server, first, `["bash", "mcp__stdio__*"]`)))
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	pending := c.prompt(sid, "e2e-mcp-block-stdio", "")
	start := waitForBlockedMCP(t, first)
	before := r.auditHead(sid)
	revision := define("second-authority", standIn, second, `["read", "mcp__stdio__*"]`)
	if err := os.WriteFile(path, revision, 0o600); err != nil {
		t.Fatal(err)
	}
	actorCall[json.RawMessage](t, c, legionacp.MethodCompact, legionacp.CompactParams{SessionID: sid.String(), Method: "new_window"})
	busy := r.waitEvent(sid, "the checkpoint with a tool still blocked", event.KindCheckpoint, func(e event.Event) bool {
		return decode[event.Checkpoint](t, e).Method != event.MethodOpen
	})
	if busy.Epoch != before.Epoch || decode[event.Checkpoint](t, busy).Definition != nil ||
		r.auditHead(sid).DefinitionDigest != before.DefinitionDigest {
		t.Fatalf("busy checkpoint switched deployment authority in %s before its tool completed", t.Name())
	}
	releaseMCP(t, start)
	pending.wait(t, 15*time.Second)
	priorHook := r.waitEvent(sid, "the prior definition's PostToolUse fact", event.KindHookRan, nil)
	if h := decode[event.HookRan](t, priorHook); h.Event != "PostToolUse" || h.Context != "first-authority" {
		t.Fatalf("the blocked call used the wrong hook authority: %+v", h)
	}
	if err := os.WriteFile(enable, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	actorCall[json.RawMessage](t, c, legionacp.MethodCompact, legionacp.CompactParams{SessionID: sid.String(), Method: "new_window"})
	testwait.Eventually(t, "the quiescent window to probe its new server", func() bool {
		_, err := os.Stat(ready)
		return err == nil
	})
	switchEpoch := r.auditHead(sid).Epoch
	nextPrompt := c.prompt(sid, "e2e-mcp-stdio", "")
	r.waitEvent(sid, "the next prompt to commit while discovery holds the lease", event.KindInput, func(ev event.Event) bool {
		return bytes.Contains(ev.Body, []byte("e2e-mcp-stdio"))
	})
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	checkpoint := r.waitEvent(sid, "the replacement checkpoint", event.KindCheckpoint, func(e event.Event) bool {
		return e.Seq > busy.Seq && decode[event.Checkpoint](t, e).Method != event.MethodOpen
	})
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(revision))
	if cp := decode[event.Checkpoint](t, checkpoint); cp.Definition == nil || cp.Definition.Digest != digest ||
		r.auditHead(sid).DefinitionDigest != digest || priorHook.Seq >= checkpoint.Seq {
		t.Fatalf("replacement checkpoint did not record digest %q after the prior hook: %+v", digest, cp.Definition)
	}
	if checkpoint.Epoch != switchEpoch {
		t.Fatalf("replacement checkpoint changed lease: epoch %d, want %d", checkpoint.Epoch, switchEpoch)
	}
	nextPrompt.wait(t, 15*time.Second)
	_, names := modelTools(t, mcpRequests(t, r, "mcp-stdio", 1)[0])
	if slices.Contains(names, "bash") || !slices.Contains(names, "read") || !slices.Contains(names, "mcp__stdio__echo") {
		t.Errorf("replacement window did not narrow its tools: %v", names)
	}
	if !slices.ContainsFunc(r.events(sid), func(ev event.Event) bool {
		return ev.Seq > checkpoint.Seq && ev.Epoch == checkpoint.Epoch && ev.Kind == event.KindHookRan &&
			decode[event.HookRan](t, ev).Context == "second-authority"
	}) {
		t.Errorf("replacement window used stale hook authority in %s for %s", t.Name(), digest)
	}
	if got := mcpLines(t, first, testserver.KindCall); len(got) != 1 {
		t.Errorf("replacement window used stale MCP authority: first server got %d calls, want 1", len(got))
	}
	if got := mcpLines(t, second, testserver.KindCall); len(got) != 1 {
		t.Errorf("replacement window did not call the new MCP server: got %d calls, want 1", len(got))
	}
}

func waitForBlockedMCP(t *testing.T, record string) testserver.Line {
	t.Helper()
	return testwait.Until(t, "the first server to block its tool call", func() (testserver.Line, bool) {
		if len(mcpLines(t, record, testserver.KindCall)) == 0 {
			return testserver.Line{}, false
		}
		return mcpLines(t, record, testserver.KindStarted)[0], true
	})
}

func releaseMCP(t *testing.T, server testserver.Line) {
	t.Helper()
	if err := syscall.Kill(server.PID, syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
}

func TestDefinitionRecordedAfterSetupRecovers(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.noAutoCompaction = true
		const body = "---\nmodel: mock/mock-model\ntools: [\"read\"]\n---\nThe repaired definition.\n"
		record := filepath.Join(r.workDir, "failed-setup-mcp.jsonl")
		broken := strings.Replace(body, `tools: ["read"]`, fmt.Sprintf(`skills: [missing-skill]
tools: ["bash", "mcp__stdio__*"]
mcpServers: {stdio: {command: %q, args: ["--record", %q, "--tools", "echo"]}}`, binary(t, "mcptestserver"), record), 1)
		path := r.file("agents/worker.md", broken)
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		if end := c.prompt(sid, "e2e-definition-source", "").wait(t, 15*time.Second); end.Code != "provider_error" {
			t.Fatalf("first setup did not fail: %+v", end)
		}
		failed := r.waitEvent(sid, "the setup failure", event.KindModelReply, nil)
		if fault := decode[event.ModelReply](t, failed).Fault; fault == nil || !strings.Contains(fault.Detail, "missing-skill") {
			t.Fatalf("first setup failed for the wrong reason: %+v", fault)
		}
		mcpRequests(t, r, "definition-source", 0)
		testwait.Eventually(t, "the failed setup lease to release", func() bool { return r.auditHead(sid).LeaseOwner == "" })
		if h := r.auditHead(sid); h.CheckpointSeq == 0 || h.DefinitionDigest != "" {
			t.Fatalf("failed setup did not leave an unrecorded opening checkpoint: %+v", h)
		}
		if starts := mcpLines(t, record, testserver.KindStarted); len(starts) != 0 {
			t.Fatalf("failed setup started an MCP server in %s: %+v", t.Name(), starts)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if end := c.prompt(sid, "e2e-definition-source", "").wait(t, 15*time.Second); end.Code != "done" {
			t.Fatalf("repaired setup did not call the model: %+v", end)
		}
		req := mcpRequests(t, r, "definition-source", 1)[0]
		reply := r.waitEvent(sid, "the first real model reply", event.KindModelReply, func(e event.Event) bool {
			return decode[event.ModelReply](t, e).Fault == nil
		})
		digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
		requestSeq := decode[event.ModelReply](t, reply).RequestSeq
		published := slices.ContainsFunc(ofKind(r.events(sid), event.KindCheckpoint), func(e event.Event) bool {
			cp := decode[event.Checkpoint](t, e)
			return e.Seq > failed.Seq && e.Seq <= requestSeq && e.Epoch == reply.Epoch && cp.Definition != nil &&
				cp.Definition.Origin == path && cp.Definition.Digest == digest
		})
		if h := r.auditHead(sid); !published || reply.Epoch <= failed.Epoch || h.DefinitionOrigin != path || h.DefinitionDigest != digest {
			t.Fatalf("recovered setup called the model without recording its definition in %s: request seq=%d, head provenance=%q %q",
				t.Name(), requestSeq, h.DefinitionOrigin, h.DefinitionDigest)
		}
		if _, names := modelTools(t, req); !slices.Contains(names, "read") || slices.Contains(names, "bash") {
			t.Fatalf("the recovered window offered the failed setup's tools: %v", names)
		}
	})
}

func TestDefinitionRecoveryPreservesRequestedCompaction(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		const input = "answer with the repaired definition"
		r, c, sid := startCompactionCase(t, m, "anthropic-messages", false, []string{"remote"}, []mockFields{
			compactionRule("repaired-definition", input, mockFields{"text": "the repaired definition answered"}),
		})
		const body = "---\nmodel: mock/d8-model\n---\nThe repaired definition.\n"
		broken := strings.Replace(body, "model:", "skills: [missing-skill]\nmodel:", 1)
		path := r.file("agents/worker.md", broken)
		if end := c.prompt(sid, input, "").wait(t, 15*time.Second); end.Code != "provider_error" {
			t.Fatalf("first setup did not fail: %+v", end)
		}
		testwait.Eventually(t, "the failed setup lease to release", func() bool { return r.auditHead(sid).LeaseOwner == "" })
		original := r.auditHead(sid)
		if original.CheckpointSeq == 0 || original.DefinitionDigest != "" {
			t.Fatalf("need an opening checkpoint from the failed setup: %+v", original)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		epoch, err := r.log.Acquire(r.ctx, sid, "audit-before-first-usable-definition")
		if err != nil {
			t.Fatal(err)
		}
		wait, release := r.holdAuditCommit(sid, event.KindCheckpoint, "method", string(event.MethodRemote))
		c.submit(t, sid, input, "")
		actorCall[json.RawMessage](t, c, legionacp.MethodCompact, legionacp.CompactParams{SessionID: sid.String(), Method: "remote"})
		requests := ofKind(r.events(sid), event.KindCompactRequested)
		if len(requests) != 1 {
			t.Fatalf("need one committed compaction request, got %+v", requests)
		}
		if err := r.log.Release(r.ctx, sid, epoch); err != nil {
			t.Fatal(err)
		}
		wantDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
		recorded := testwait.Until(t, "the first usable definition checkpoint to commit", func() (sessionlog.Head, bool) {
			h := r.auditHead(sid)
			return h, h.Epoch > epoch && h.CheckpointSeq > original.CheckpointSeq && h.DefinitionDigest == wantDigest
		})
		if !recorded.CompactPending {
			t.Fatalf("opening checkpoint made recovery skip the requested compaction in %s", t.Name())
		}
		pid := wait()
		r.abortAuditCommit(pid)
		if h := r.auditHead(sid); h.CheckpointSeq != recorded.CheckpointSeq {
			t.Fatalf("the compaction had already committed in the killed lease: %+v", h)
		}
		release()
		r.start(r.driverRole())
		// The prompt also wakes a driver whose database queue incorrectly lost the compact request.
		if end := r.dial().prompt(sid, input, "").wait(t, 20*time.Second); end.Code != "done" {
			t.Fatalf("the restarted driver did not answer: %+v", end)
		}
		testwait.Eventually(t, "the restarted lease to release", func() bool { return r.auditHead(sid).LeaseOwner == "" })
		evs := r.events(sid)
		compacted := slices.ContainsFunc(ofKind(evs, event.KindCheckpoint), func(e event.Event) bool {
			cp := decode[event.Checkpoint](t, e)
			return e.Seq > recorded.CheckpointSeq && e.Epoch > recorded.Epoch &&
				cp.Method == event.MethodRemote && cp.RequestSeq == requests[0].Seq
		})
		for _, ev := range ofKind(evs, event.KindCompactionFailed) {
			if ev.Epoch > recorded.Epoch && decode[event.CompactionFailed](t, ev).Reason == event.ReasonNothingToCompact {
				t.Errorf("opening checkpoint made recovery skip the requested compaction in %s", t.Name())
			}
		}
		if !recorded.CompactPending || !compacted {
			t.Fatalf("recovered setup lost a requested compaction in %s: pending=%v, compacted after restart=%v",
				t.Name(), recorded.CompactPending, compacted)
		}
	})
}

func TestBusyLegacyWindowDoesNotRecordDefinition(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.noAutoCompaction = true
		record := filepath.Join(r.workDir, "legacy-mcp.jsonl")
		writeMCPDefinition(r, "worker", binary(t, "mcptestserver"), record, "block")
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		c.prompt(sid, "e2e-definition-source", "").wait(t, 15*time.Second)
		testwait.Eventually(t, "the warm-up lease to release", func() bool { return r.auditHead(sid).LeaseOwner == "" })
		db, err := pgxConnect(r.ctx, r.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close(context.WithoutCancel(r.ctx))
		if _, err := db.Exec(r.ctx, `update sessions set definition_origin = '', definition_digest = '' where id = $1`, sid); err != nil {
			t.Fatal(err)
		}
		pending := c.prompt(sid, "e2e-mcp-block-stdio", "")
		start := waitForBlockedMCP(t, record)
		actorCall[json.RawMessage](t, c, legionacp.MethodCompact, legionacp.CompactParams{SessionID: sid.String(), Method: "new_window"})
		checkpoint := r.waitEvent(sid, "the busy legacy checkpoint", event.KindCheckpoint, func(e event.Event) bool {
			return decode[event.Checkpoint](t, e).Method != event.MethodOpen
		})
		if decode[event.Checkpoint](t, checkpoint).Definition != nil || r.auditHead(sid).DefinitionDigest != "" {
			t.Fatalf("busy legacy checkpoint recorded a definition in %s", t.Name())
		}
		releaseMCP(t, start)
		pending.wait(t, 15*time.Second)
	})
}

func TestEmbeddedDefinitionDoesNotReloadDeploymentAuthority(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.noAutoCompaction = true
		r.startAll()
		c := r.dial()
		req := acp.NewSessionRequest{Cwd: r.workDir, McpServers: []acp.McpServer{}}
		const body = "---\nmodel: mock/mock-model\ntools: [read]\n---\nClient definition."
		if err := req.Meta.Set(legionacp.KeyAgentDefinition, legionacp.AgentDefinition{Name: "worker", Body: body}); err != nil {
			t.Fatal(err)
		}
		resp, err := c.conn.NewSession(c.ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		sid := uuid.MustParse(string(resp.SessionId))
		c.prompt(sid, "e2e-definition-source", "").wait(t, 15*time.Second)
		open := decode[event.Checkpoint](t, r.waitEvent(sid, "the embedded session's open window", event.KindCheckpoint, nil))
		if open.WindowHead == nil {
			t.Fatal("the embedded session did not record a window head")
		}
		record := filepath.Join(r.workDir, "untrusted-to-deployment.jsonl")
		writeMCPDefinition(r, "worker", binary(t, "mcptestserver"), record, "echo")
		actorCall[json.RawMessage](t, c, legionacp.MethodCompact, legionacp.CompactParams{SessionID: sid.String(), Method: "new_window"})
		ck := r.waitEvent(sid, "the embedded session checkpoint", event.KindCheckpoint, func(ev event.Event) bool {
			return decode[event.Checkpoint](t, ev).Method != event.MethodOpen
		})
		cp := decode[event.Checkpoint](t, ck)
		if cp.Definition != nil || cp.WindowHead == nil || len(cp.WindowHead.MCPServers) != 0 ||
			!slices.EqualFunc(cp.WindowHead.Tools, open.WindowHead.Tools, func(a, b event.ToolSpec) bool { return a.Name == b.Name }) {
			t.Fatalf("the embedded session acquired deployment authority: opened=%+v replacement=%+v", open.WindowHead, cp.WindowHead)
		}
		if h := r.auditHead(sid); h.DefinitionOrigin != "embedded:worker" || h.DefinitionDigest != fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body))) {
			t.Fatalf("the embedded provenance changed: %+v", h)
		}
		if len(mcpLines(t, record, testserver.KindStarted)) != 0 {
			t.Fatal("the embedded session started a deployment MCP server")
		}
	})
}

func TestPinnedDefinitionKeepsMCPToolsAfterSetupRecovers(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.noAutoCompaction = true
		record := filepath.Join(r.dir, "pinned-mcp.jsonl")
		server, err := testserver.New(nil, testserver.Echo).Record(record)
		if err != nil {
			t.Fatal(err)
		}
		http := httptest.NewServer(server.Handler())
		t.Cleanup(http.Close)
		r.startAll()
		c := r.dial()
		body := fmt.Sprintf(`---
model: recovered/mock-model
tools: ["mcp__stdio__*"]
mcpServers: {stdio: {type: http, url: %q}}
---
Use the configured MCP tool.
`, http.URL)
		req := acp.NewSessionRequest{Cwd: r.workDir, McpServers: []acp.McpServer{}}
		if err := req.Meta.Set(legionacp.KeyAgentDefinition, legionacp.AgentDefinition{Name: "pinned", Body: body}); err != nil {
			t.Fatal(err)
		}
		resp, err := c.conn.NewSession(c.ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		sid := uuid.MustParse(string(resp.SessionId))
		if end := c.prompt(sid, "e2e-definition-source", "").wait(t, 15*time.Second); end.Code != "provider_error" {
			t.Fatalf("the pinned session did not fail before the route was installed: %+v", end)
		}
		failed := r.waitEvent(sid, "the missing route fault", event.KindModelReply, nil)
		if fault := decode[event.ModelReply](t, failed).Fault; fault == nil || !strings.Contains(fault.Detail, `no provider "recovered"`) {
			t.Fatalf("setup failed for the wrong reason: %+v", fault)
		}
		before := r.auditHead(sid)
		digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
		if before.DefinitionDigest != digest || before.DefinitionOrigin != "embedded:pinned" || before.CheckpointSeq == 0 {
			t.Fatalf("the failed setup did not have an already recorded definition: %+v", before)
		}
		models, err := os.ReadFile(r.modelsFile)
		if err != nil {
			t.Fatal(err)
		}
		models = bytes.Replace(models, []byte("  mock:\n"), []byte("  recovered:\n"), 1)
		models = bytes.Replace(models, []byte("default: [mock/mock-model]"), []byte("default: [recovered/mock-model]"), 1)
		if err := os.WriteFile(r.modelsFile, models, 0o600); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the failed setup to release its lease", func() bool { return r.auditHead(sid).LeaseOwner == "" })
		r.kill9(r.driverRole())
		r.start(r.driverRole())
		if end := r.dial().prompt(sid, "e2e-mcp-stdio", "").wait(t, 20*time.Second); end.Code != "done" {
			t.Fatalf("the repaired pinned session did not finish: %+v", end)
		}
		requests := r.model.forRule(t, "mcp-stdio")
		if len(requests) == 0 {
			t.Fatal("the recovered session did not send a model request")
		}
		_, names := modelTools(t, requests[0])
		if !slices.Contains(names, "mcp__stdio__echo") {
			t.Fatalf("recovered pinned setup hid its MCP tool in %s: %v", t.Name(), names)
		}
		if len(requests) != 2 {
			t.Fatalf("the recovered tool turn made %d model requests, want the call and its follow-up", len(requests))
		}
		if n := len(mcpLines(t, record, testserver.KindCall)); n != 1 {
			t.Fatalf("the recovered session called its pinned server %d times, want 1", n)
		}
		if after := r.auditHead(sid); after.Epoch <= before.Epoch || after.CheckpointSeq != before.CheckpointSeq || after.DefinitionDigest != digest {
			t.Fatalf("recovery changed the pinned definition or opened another window: %+v", after)
		}
	})
}

func TestUnreadableDefinitionDoesNotOfferBundleMCP(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.noAutoCompaction = true
		http := httptest.NewServer(testserver.New(nil, testserver.Echo).Handler())
		t.Cleanup(http.Close)
		bundle := filepath.Join(r.dir, "bundle")
		if err := os.MkdirAll(filepath.Join(bundle, ".claude-plugin"), 0o755); err != nil {
			t.Fatal(err)
		}
		r.file("bundle/.claude-plugin/plugin.json", fmt.Sprintf(
			`{"name":"deployment","mcpServers":{"deployment":{"type":"http","url":%q}}}`, http.URL))
		r.hookConfig(hookGroups{}, fmt.Sprintf("    bundles: [%q]\n", bundle))
		path := r.file("agents/worker.md", "---\nmodel: mock/mock-model\nbundles: []\ntools: [read]\n---\nUse only the read tool.\n")
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		if end := c.prompt(sid, "e2e-definition-source", "").wait(t, 15*time.Second); end.Code != "done" {
			t.Fatalf("the original definition did not answer: %+v", end)
		}
		testwait.Eventually(t, "the original lease to release", func() bool { return r.auditHead(sid).LeaseOwner == "" })
		before := r.auditHead(sid)
		if before.DefinitionDigest == "" || before.DefinitionOrigin != path || before.Spec.AgentDigest != "" {
			t.Fatalf("need a recorded deployment definition: %+v", before)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		db, err := pgxConnect(r.ctx, r.dsn)
		if err != nil {
			t.Fatal(err)
		}
		cleanup := context.WithoutCancel(r.ctx)
		defer db.Close(cleanup)
		tx, err := db.Begin(r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(cleanup)
		if _, err := tx.Exec(r.ctx, `lock table agent_definitions in access exclusive mode`); err != nil {
			t.Fatal(err)
		}
		if tag, err := tx.Exec(r.ctx, `update agent_definitions set body = $2 where digest = $1`,
			before.DefinitionDigest, []byte("not a definition")); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("corrupt the stored definition in the test database: %v, %v", tag, err)
		}
		// The gateway estimates prompt size by reading the same definition table.
		// Append the wake directly so only the driver waits on the definition lock.
		wake := auditEvent(t, event.KindInput, event.Input{
			DeliveryID: "audit-unreadable-definition", Source: event.SourceACP, Wake: true,
			Items: []event.Item{event.Text(event.RoleUser, "e2e-definition-source")},
		})
		if _, _, err := r.log.AppendInput(r.ctx, sid, event.Person("e2e-owner@example.com"), wake, sessionlog.AppendOpts{}); err != nil {
			t.Fatal(err)
		}
		// The driver has loaded the snapshot but cannot yet read the definition.
		// Both events must land after that snapshot so workspace_set is fed live.
		testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the driver to load the blocked definition", func() bool {
			var waiting bool
			if err := tx.QueryRow(r.ctx, `select exists (
				select 1 from pg_locks where relation = 'agent_definitions'::regclass
				and not granted and $1 = any(pg_blocking_pids(pid))
			)`, int32(db.PgConn().PID())).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting
		})
		actorCall[json.RawMessage](t, c, legionacp.MethodWorkspace, legionacp.WorkspaceParams{
			SessionID: sid.String(), Reason: legionacp.WorkspaceRelease,
		})
		actorCall[json.RawMessage](t, c, legionacp.MethodCompact, legionacp.CompactParams{SessionID: sid.String(), Method: "new_window"})
		if err := tx.Commit(r.ctx); err != nil {
			t.Fatal(err)
		}
		move := r.waitEvent(sid, "the live workspace release", event.KindWorkspaceSet, nil)
		checkpoint := r.waitEvent(sid, "the compaction with an unreadable definition", event.KindCheckpoint, func(ev event.Event) bool {
			return ev.Seq > move.Seq && decode[event.Checkpoint](t, ev).Method == event.MethodNewWindow
		})
		failed := r.waitEvent(sid, "the unreadable definition fault", event.KindModelReply, func(ev event.Event) bool {
			return ev.Epoch == checkpoint.Epoch && decode[event.ModelReply](t, ev).Fault != nil
		})
		if fault := decode[event.ModelReply](t, failed).Fault; !strings.Contains(fault.Detail, "bytes do not match its digest") {
			t.Fatalf("setup did not reject the stored bytes: %+v", fault)
		}
		cp := decode[event.Checkpoint](t, checkpoint)
		if cp.WindowHead == nil || cp.Definition != nil || r.auditHead(sid).DefinitionDigest != before.DefinitionDigest {
			t.Fatalf("the compaction did not keep the recorded definition: %+v", cp)
		}
		var mcpTools []string
		for _, tool := range cp.WindowHead.Tools {
			if tool.MCP != nil {
				mcpTools = append(mcpTools, tool.Name)
			}
		}
		if len(mcpTools) != 0 || len(cp.WindowHead.MCPServers) != 0 {
			t.Fatalf("unreadable definition offered deployment MCP in %s: tools=%v, servers=%d",
				t.Name(), mcpTools, len(cp.WindowHead.MCPServers))
		}
	})
}

func TestFailedDefinitionReloadStopsDiscovery(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.noAutoCompaction = true
		original := filepath.Join(r.workDir, "active.jsonl")
		replacement := filepath.Join(r.workDir, "candidate.jsonl")
		server := binary(t, "mcptestserver")
		writeMCPDefinition(r, "worker", server, original, "block,echo")
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		c.prompt(sid, "e2e-mcp-stdio", "").wait(t, 15*time.Second)
		before := r.auditHead(sid)
		db, err := pgxConnect(r.ctx, r.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close(context.WithoutCancel(r.ctx))
		if _, err := db.Exec(r.ctx, `
			create sequence rejected_window;
			create function reject_window() returns trigger language plpgsql as $$
			begin
				if new.kind = 'checkpoint' and new.body->>'method' <> 'open' then
					perform nextval('rejected_window');
					raise exception 'test refused replacement checkpoint';
				end if;
				return new;
			end $$;
			create trigger reject_window before insert on events for each row execute function reject_window()`); err != nil {
			t.Fatal(err)
		}
		placement := "executor"
		if m == together {
			placement = "driver"
		}
		r.file("agents/worker.md", fmt.Sprintf(`---
model: mock/mock-model
mcpServers: {stdio: {command: %q, args: ["--record", %q, "--tools", "echo"], legionPlacement: %s}}
---
Run with the replacement.
`, server, replacement, placement))
		actorCall[json.RawMessage](t, c, legionacp.MethodCompact, legionacp.CompactParams{SessionID: sid.String(), Method: "new_window"})
		testwait.Eventually(t, "PostgreSQL to reject the checkpoint write", func() bool {
			var attempted bool
			if err := db.QueryRow(r.ctx, `select is_called from rejected_window`).Scan(&attempted); err != nil {
				t.Fatal(err)
			}
			return attempted
		})
		starts := mcpLines(t, replacement, testserver.KindStarted)
		if len(starts) == 0 {
			t.Fatal("replacement discovery started no server before the rejected write")
		}
		for _, started := range starts {
			testwait.Eventually(t, "the replacement's discovery server to stop", func() bool {
				return errors.Is(syscall.Kill(started.PID, 0), syscall.ESRCH)
			})
		}
		if len(mcpLines(t, replacement, testserver.KindCall)) != 0 {
			t.Fatal("a tool called the uncommitted replacement server")
		}
		if got := r.auditHead(sid); got.DefinitionDigest != before.DefinitionDigest || got.CheckpointSeq != before.CheckpointSeq {
			t.Fatalf("failed checkpoint changed active revision: before=%+v after=%+v", before, got)
		}
	})
}

func TestMCPLargeResult(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		_, url, remote := r.mcpHTTP(testserver.Big)
		stdio := r.mcpConfig("big", r.mcpBearer(url))
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		c.prompt(sid, "e2e-mcp-big", "").wait(t, 15*time.Second)
		evs := r.events(sid)
		for name, path := range map[string]string{"stdio": stdio, "http": remote} {
			call := mcpPlan(t, evs, "mcp__"+name+"__big")
			shown := r.shownResult(t, "mcp-big", call)
			ev, res, ok := resultOf(t, evs, call)
			if !ok {
				t.Fatal("the MCP result is absent from the log")
			}
			if len(shown.text) >= 33<<10 {
				t.Fatalf("large MCP result has %d model-visible bytes", len(shown.text))
			}
			if !strings.Contains(shown.text, fmt.Sprintf("event %d", ev.Seq)) {
				t.Fatalf("large MCP result does not refer to event %d", ev.Seq)
			}
			if res.OutputRef == nil {
				t.Fatal("large MCP result has no chunk reference")
			}
			got, err := r.log.Chunks(r.ctx, sid, call, res.OutputRef.From, res.OutputRef.To)
			wire := mcpWireResult(t, path, call)
			if err != nil || !bytes.Equal(got, wire) || !bytes.Equal(ev.Raw, got) || !bytes.Contains(got, []byte(`\u0000`)) {
				t.Fatalf("%s chunks do not hold the exact server result (%d bytes): %v", name, len(got), err)
			}
		}
		c.prompt(sid, "e2e-mcp-history", "").wait(t, 15*time.Second)
		historyCall := mcpPlan(t, r.events(sid), "history")
		result := r.shownResult(t, "mcp-history", historyCall)
		if result.isError || result.text != strings.Repeat("x", 64<<10) {
			t.Fatalf("history did not return the middle chunk: %d bytes, isError=%v", len(result.text), result.isError)
		}
	})
}

func TestMCPCallMayHaveRun(t *testing.T) {
	for role, name := range map[string]string{"executor": "stdio", "driver": "http"} {
		t.Run(role+"_side", func(t *testing.T) {
			forEachMode(t, func(t *testing.T, m mode) {
				r := newRig(t, m)
				crashed := role
				if m == together {
					crashed = "run"
				}
				srv, url, remote := r.mcpHTTP(testserver.Block)
				stdio := r.mcpConfig("block", r.mcpBearer(url))
				record := stdio
				if name == "http" {
					record = remote
				}
				r.startAll()
				c := r.dial()
				sid := r.session(c)
				rule := "mcp-block-" + name
				pending := c.prompt(sid, "e2e-"+rule, "")
				call := testwait.Until(t, "the MCP server to receive the call", func() (testserver.Line, bool) {
					lines := mcpLines(t, record, testserver.KindCall)
					if len(lines) == 0 {
						return testserver.Line{}, false
					}
					return lines[0], true
				})
				id := mcpPlan(t, r.events(sid), "mcp__"+name+"__block")
				started := ofKind(r.events(sid), event.KindToolStarted)
				if len(started) != 1 || decode[event.ToolStarted](t, started[0]).CallID != id || call.Meta[legionacp.KeyToolCallID] != id {
					t.Fatal("server received MCP call without tool_started")
				}
				if role == "driver" && !strings.HasPrefix(decode[event.ToolStarted](t, started[0]).ExecutorID, "driver:") {
					t.Fatal("driver-side MCP call has no driver start")
				}
				r.kill9(crashed)
				srv.Release()
				r.start(crashed)
				waitMCP := func() {
					testwait.Eventually(t, "the lost MCP call to settle without a resend", func() bool {
						lines := mcpLines(t, record, testserver.KindCall)
						if len(lines) > 1 {
							t.Fatalf("the server got %d requests for one call (%s)", len(lines), t.Name())
						}
						_, _, ok := resultOf(t, r.events(sid), id)
						return ok
					})
				}
				waitMCP()
				if m == apart {
					pending.wait(t, 15*time.Second)
				} else {
					r.waitTurnEnd(sid, 1)
				}
				mcpNoResend(t, record)
				_, res, _ := resultOf(t, r.events(sid), id)
				if res.Status != event.StatusMayHaveRun || !strings.Contains(r.shownResult(t, rule, id).text, "may have run") {
					t.Fatalf("lost call = %s; want may_have_run", res.Status)
				}
				r.kill9(crashed)
				r.start(crashed)
				if m == together {
					c = r.dial()
				}
				c.prompt(sid, "e2e-resume", "").wait(t, 15*time.Second)
				waitMCP()
				mcpNoResend(t, record)
			})
		})
	}
}

func mcpNoResend(t *testing.T, record string) {
	t.Helper()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	ticks := time.NewTicker(20 * time.Millisecond)
	defer ticks.Stop()
	for {
		if lines := mcpLines(t, record, testserver.KindCall); len(lines) > 1 {
			t.Fatalf("the server got %d requests for one call (%s)", len(lines), t.Name())
		}
		select {
		case <-timer.C:
			return
		case <-ticks.C:
		}
	}
}

func TestChildMCPNarrowing(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		_, url, _ := r.mcpHTTP(testserver.Echo)
		r.mcpConfig("echo", r.mcpBearer(url))
		r.file("agents/worker.md", "---\nname: worker\nmodel: mock/mock-model\ntools: [task, 'mcp__stdio__*', 'mcp__http__*']\n---\nRun the scenario.\n")
		r.startAll()
		c := r.dial()
		parent := r.session(c)
		c.prompt(parent, "e2e-mcp-task", "").wait(t, 15*time.Second)
		child := r.child(parent)
		r.waitTurnEnd(child, 1)
		reqs := mcpRequests(t, r, "mcp-stdio", 2)
		_, names := modelTools(t, reqs[0])
		if !slices.Contains(names, "mcp__stdio__echo") || slices.Contains(names, "mcp__http__echo") {
			t.Fatalf("child MCP tools: %v", names)
		}
		c.prompt(parent, "e2e-mcp-denied", "").wait(t, 15*time.Second)
		children, err := r.log.Children(r.ctx, parent)
		if err != nil || len(children) != 1 {
			t.Fatalf("a child without parent authority was created: %v, %v", children, err)
		}
		results := mcpRequests(t, r, "mcp-denied", 2)[1].toolResults()
		if !slices.ContainsFunc(results, func(r toolResultBlock) bool { return r.isError && strings.Contains(r.text, "mcp__other__*") }) {
			t.Fatalf("out-of-scope tool request was not refused: %+v", results)
		}
	})
}

func TestACPClientServers(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		record := filepath.Join(r.dir, "acp-http.jsonl")
		srv, err := testserver.New(nil, testserver.A, testserver.B).Record(record)
		if err != nil {
			t.Fatal(err)
		}
		remote := httptest.NewServer(srv.RequireBearer("client-bearer"))
		defer remote.Close()
		r.file("agents/worker.md", "---\nname: worker\nmodel: mock/mock-model\ntools: [mcp__dispatch__a]\n---\nRun the scenario.\n")
		r.startAll()
		c := r.dial()
		sid := openMCP(t, r, c, "", acp.McpServer{Http: &acp.McpServerHttpInline{Name: "dispatch", Type: "http", Url: remote.URL, Headers: []acp.HttpHeader{{Name: "Authorization", Value: "Bearer client-bearer"}, {Name: testserver.SessionHeader, Value: "client-session"}}}})
		c.prompt(sid, "e2e-mcp-dispatch", "").wait(t, 15*time.Second)
		_, names := modelTools(t, mcpRequests(t, r, "mcp-dispatch", 2)[0])
		if !slices.Contains(names, "mcp__dispatch__a") || slices.Contains(names, "mcp__dispatch__b") {
			t.Fatalf("ACP MCP allowlist: %v", names)
		}
		lines := mcpLines(t, record, testserver.KindCall)
		if len(lines) != 1 || lines[0].Session != "client-session" {
			t.Fatalf("ACP server did not get configured headers: %+v", lines)
		}
		checkMCPServerGrants(t, r, sid)
		var stdio acp.McpServer
		if err := json.Unmarshal([]byte(`{"name":"client-stdio","command":"true","args":[],"env":[]}`), &stdio); err != nil {
			t.Fatal(err)
		}
		if _, err := r.mcpSession(c, "", stdio); err == nil || !strings.Contains(err.Error(), "client-stdio") {
			t.Fatalf("ACP stdio refusal = %v", err)
		}
	})
}

func checkMCPServerGrants(t *testing.T, r *rig, sid uuid.UUID) {
	t.Helper()
	conn, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(r.ctx)
	for _, role := range []string{"driver", "gateway", "executor", "reader"} {
		for _, privilege := range []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"} {
			var got bool
			err := conn.QueryRow(r.ctx, `select has_table_privilege($1, 'session_mcp_servers', $2)`, "agentsession_"+role, privilege).Scan(&got)
			want := (role == "driver" && privilege == "SELECT") || (role == "gateway" && privilege == "INSERT")
			if err != nil || got != want {
				t.Fatalf("%s grants %s on client MCP credentials: got %v (%v), want %v", role, privilege, got, err, want)
			}
		}
	}
	if _, err := conn.Exec(r.ctx, "set role agentsession_driver"); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := conn.QueryRow(r.ctx, `select servers->0->'headers'->>'X-Test-Session' from session_mcp_servers where session = $1`, sid).Scan(&got); err != nil || got != "client-session" {
		t.Fatalf("driver could not read the ACP session's stored header: %v", err)
	}
}

func writeMCPDefinition(r *rig, agent, command, record, toolList string) {
	r.t.Helper()
	def := fmt.Sprintf(`---
name: %s
model: mock/mock-model
mcpServers:
  stdio:
    command: %q
    args: ["--record", %q, "--tools", %q]
---
Run the scenario.
`, agent, command, record, toolList)
	r.file("agents/"+agent+".md", def)
}

func TestMCPConnectionsBySettings(t *testing.T) {
	for _, same := range []bool{true, false} {
		t.Run(fmt.Sprint(same), func(t *testing.T) {
			r := newRig(t, apart)
			server := binary(t, "mcptestserver")
			firstLog := filepath.Join(r.workDir, "first.jsonl")
			laterLog := firstLog
			if !same {
				laterLog = filepath.Join(r.workDir, "later.jsonl")
			}
			writeMCPDefinition(r, "worker", server, firstLog, "block,echo")
			writeMCPDefinition(r, "peer", server, laterLog, "block,echo")
			r.startAll()
			c := r.dial()
			sid := r.session(c)
			pending := c.prompt(sid, "e2e-mcp-block-stdio", "")
			start := testwait.Until(t, "the first stdio server to receive its blocked call", func() (testserver.Line, bool) {
				if len(mcpLines(t, firstLog, testserver.KindCall)) == 0 {
					return testserver.Line{}, false
				}
				return mcpLines(t, firstLog, testserver.KindStarted)[0], true
			})
			req := acp.NewSessionRequest{Cwd: r.workDir, McpServers: []acp.McpServer{}}
			if err := req.Meta.Set(legionacp.KeyAgent, "peer"); err != nil {
				t.Fatal(err)
			}
			opened, err := c.conn.NewSession(c.ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			peer := uuid.MustParse(string(opened.SessionId))
			c.prompt(peer, "e2e-mcp-stdio", "").wait(t, 15*time.Second)
			peerEvents := r.events(peer)
			_, peerResult, peerOK := resultOf(t, peerEvents, mcpPlan(t, peerEvents, "mcp__stdio__echo"))
			if !peerOK || peerResult.Status != event.StatusOK || resultText(peerResult) != "stdio-answer" {
				t.Fatalf("the second definition did not call its MCP tool: %s", peerResult.Status)
			}
			if err := syscall.Kill(start.PID, syscall.SIGUSR1); err != nil && err != syscall.ESRCH {
				t.Fatal(err)
			}
			pending.wait(t, 15*time.Second)
			events := r.events(sid)
			_, result, ok := resultOf(t, events, mcpPlan(t, events, "mcp__stdio__block"))
			if !ok || result.Status != event.StatusOK || resultText(result) != "released" {
				t.Fatalf("opening a second definition interrupted the first call: %s", result.Status)
			}
			c.prompt(sid, "e2e-mcp-stdio", "").wait(t, 15*time.Second)
			if starts := mcpLines(t, firstLog, testserver.KindStarted); len(starts) != 1 {
				t.Fatalf("the first configuration started %d processes, want one", len(starts))
			}
			if !same {
				if starts := mcpLines(t, laterLog, testserver.KindStarted); len(starts) != 1 {
					t.Fatalf("the distinct configuration started %d processes, want one", len(starts))
				}
			}
		})
	}
}

func TestChildMCPServerSettings(t *testing.T) {
	for _, tc := range []struct{ rule, agent, want string }{
		{"mcp-child-identical", "peer", ""},
		{"mcp-child-repointed", "other", "different MCP server"},
		{"mcp-child-missing", "missing", "no MCP server"},
		{"mcp-child-default", "missing", ""},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			r := newRig(t, together)
			server := binary(t, "mcptestserver")
			record := filepath.Join(r.workDir, "parent.jsonl")
			writeMCPDefinition(r, "worker", server, record, "echo")
			writeMCPDefinition(r, "peer", server, record, "echo")
			writeMCPDefinition(r, "other", "/bin/false", record, "echo")
			r.file("agents/missing.md", "---\nname: missing\nmodel: mock/mock-model\n---\nRun the scenario.\n")
			r.startAll()
			c := r.dial()
			sid := r.session(c)
			c.prompt(sid, "e2e-"+tc.rule, "").wait(t, 15*time.Second)
			children, err := r.log.Children(r.ctx, sid)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want != "" {
				events := r.events(sid)
				_, result, ok := resultOf(t, events, mcpPlan(t, events, "task"))
				if len(children) != 0 || !ok || result.Status != event.StatusError || !strings.Contains(resultText(result), tc.want) {
					t.Fatalf("child %s was not refused for its MCP configuration: children=%v, %s", tc.agent, children, resultText(result))
				}
				return
			}
			if len(children) != 1 {
				t.Fatalf("the child was not created: %v", children)
			}
			r.waitTurnEnd(children[0], 1)
			if tc.rule == "mcp-child-default" {
				_, names := modelTools(t, mcpRequests(t, r, "mcp-default-child-turn", 1)[0])
				if slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, "mcp__") }) {
					t.Fatalf("the child was offered an MCP server it does not have: %v", names)
				}
				return
			}
			calls := mcpLines(t, record, testserver.KindCall)
			if len(calls) != 1 || calls[0].Meta[legionacp.KeySessionID] != children[0].String() {
				t.Fatalf("the child did not call its MCP tool: %+v", calls)
			}
		})
	}
}

func TestACPClientMCPConnectionErrorKeepsURLPrivate(t *testing.T) {
	r := newRig(t, together)
	remote := httptest.NewServer(nil)
	remote.Close()
	r.startAll()
	c := r.dial()
	const marker = "private-query-marker"
	sid := openMCP(t, r, c, "", acp.McpServer{Http: &acp.McpServerHttpInline{
		Name: "dispatch", Type: "http", Url: remote.URL + "/mcp?key=" + marker,
	}})
	c.prompt(sid, "e2e-resume", "").wait(t, 15*time.Second)
	ev := r.waitEvent(sid, "the first checkpoint", event.KindCheckpoint, nil)
	cp := decode[event.Checkpoint](t, ev)
	if cp.WindowHead == nil || len(cp.WindowHead.MCPServers) != 1 || cp.WindowHead.MCPServers[0].Error == "" {
		t.Fatal("the checkpoint did not report the unavailable MCP server")
	}
	if bytes.Contains(ev.Body, []byte(marker)) {
		t.Fatal("the session checkpoint disclosed the client's MCP query credential")
	}
	t.Run("call_after_server_stops", func(t *testing.T) {
		r := newRig(t, together)
		srv := testserver.New(nil, testserver.A)
		remote := httptest.NewServer(srv.Handler())
		defer remote.Close()
		r.startAll()
		c := r.dial()
		sid := openMCP(t, r, c, "", acp.McpServer{Http: &acp.McpServerHttpInline{
			Name: "dispatch", Type: "http", Url: remote.URL + "/mcp?key=" + marker,
		}})
		c.prompt(sid, "e2e-resume", "").wait(t, 15*time.Second)
		checkpoint := decode[event.Checkpoint](t, r.waitEvent(sid, "the first checkpoint", event.KindCheckpoint, nil))
		if checkpoint.WindowHead == nil || !slices.ContainsFunc(checkpoint.WindowHead.Tools, func(t event.ToolSpec) bool { return t.Name == "mcp__dispatch__a" }) {
			t.Fatal("the client MCP server did not list its tool before it stopped")
		}
		remote.Close()
		c.prompt(sid, "e2e-mcp-dispatch", "").wait(t, 15*time.Second)
		events := r.events(sid)
		call := mcpPlan(t, events, "mcp__dispatch__a")
		ev, result, ok := resultOf(t, events, call)
		if !ok || !result.Result.IsError {
			t.Fatal("the stopped server did not return an MCP tool error")
		}
		if bytes.Contains(ev.Body, []byte(marker)) || bytes.Contains(ev.Raw, []byte(marker)) {
			t.Fatal("the tool result disclosed the client's MCP query credential")
		}
	})
}

func TestChildMCPServerPrefix(t *testing.T) {
	r := newRig(t, together)
	server := binary(t, "mcptestserver")
	record := filepath.Join(r.workDir, "nested-mcp.jsonl")
	r.harnessConfig = r.file("mcp.yaml", fmt.Sprintf(`harness:
  extensions:
    mcp_servers:
      a:
        command: %q
        args: ["--tools", "echo"]
      a__b:
        command: %q
        args: ["--record", %q, "--tools", "echo"]
`, server, server, record))
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	c.prompt(sid, "e2e-mcp-prefix-child", "").wait(t, 15*time.Second)
	children, err := r.log.Children(r.ctx, sid)
	if err != nil || len(children) != 1 {
		t.Fatalf("the narrower MCP server grant did not create a child: %v, %v", children, err)
	}
	r.waitTurnEnd(children[0], 1)
	if calls := mcpLines(t, record, testserver.KindCall); len(calls) != 1 || calls[0].Meta[legionacp.KeySessionID] != children[0].String() {
		t.Fatalf("the child did not call the granted MCP server: %+v", calls)
	}
}
