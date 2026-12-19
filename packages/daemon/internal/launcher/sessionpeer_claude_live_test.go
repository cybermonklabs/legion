//go:build linux

package launcher

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The inputs of TestARealClaudeCodeBridgesJournalIsAdmittedThroughTheWriterProxy, which skips
// without both: a native Claude Code build and a `legion` built from this checkout, each an
// absolute path. The guard keeps them (guardKeep).
const (
	liveClaudeCodeEnv = "LEGION_TEST_CLAUDE_CODE"
	liveLegionEnv     = "LEGION_TEST_LEGION_BINARY"
	// liveKeyVariable is where Claude Code reads its API key; the local Messages API checks none.
	liveKeyVariable = "ANTHROPIC_API_KEY"
)

func init() {
	guardKeep = append(guardKeep, liveClaudeCodeEnv, liveLegionEnv)
}

// A real Claude Code generation under a writer audience, as the daemon starts one in a gVisor
// issue pod: the real launcher, its session proxy signing in with the writer token through a dialer
// that stands for the Cloud SQL connector, the real role-init, and under the shim's stand-in (the
// real shim needs a daemon) the real `legion claude-bridge` running real Claude Code against a local
// Messages API. The start names the bridge's `legion` as agentExecutable, and the shim's child
// reaches it through the start wrapper and the plugin selector, two `/bin/sh -c … exec "$@"`
// layers, as the daemon's start does; Claude Code runs the daemon's flags (claudelaunch.Argv) with
// no plugin and no MCP server, since the Send reaches the bridge's inbox as claude-envoy would
// deliver it, and the save gate on, as for a pod that keeps no volume.
//
// One person's Send is taken and its settled line read and acknowledged, so the take and the ack
// are durable in the journal's row. The generation then stops, its configuration directory is
// emptied, as a new pod's disk holds none of it, and a second generation resumes: the launcher
// restores the transcript and the journal from their rows, the bridge reads its journal's row as it
// opens, all through that generation's proxy, and the same Send given again is answered taken with
// no second hand-over. The proxy logs no refusal in either generation, and the process it pinned is
// the shim's direct child running the bridge's executable, with Claude Code under it.
func TestARealClaudeCodeBridgesJournalIsAdmittedThroughTheWriterProxy(t *testing.T) {
	// Not parallel: it writes the package variables roleHome (useRoleLayout), launcherExecutable
	// (roleExecutable) and ptraceScopeFile (useTraceScope), and environment variables of the whole
	// process (sessionDatabaseAt).
	claudeCode, legion := os.Getenv(liveClaudeCodeEnv), os.Getenv(liveLegionEnv)
	if claudeCode == "" || legion == "" {
		t.Skipf("%s and %s name no Claude Code and no legion to run", liveClaudeCodeEnv, liveLegionEnv)
	}
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	requireRoleNamespaces(t)
	useTraceScope(t, "1\n")
	dsn := testdb.PlainDatabase(t, "legion_launcher_claude_live_test")
	database, dialer := sessionDatabaseAt(t, dsn)
	database.ImpersonateServiceAccount, database.WriterAudience = testServiceAccount, testWriterAudience

	scratch := namespaceScratch(t, "")
	exe := roleExecutable(t, scratch)
	bin := filepath.Join(scratch, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]*string{"legion": &legion, "claude": &claudeCode} {
		to := filepath.Join(bin, name)
		if err := copyExecutable(*path, to); err != nil {
			t.Fatal(err)
		}
		// The exe link of a process names its executable with every link resolved.
		resolved, err := filepath.EvalSymlinks(to)
		if err != nil {
			t.Fatal(err)
		}
		*path = resolved
	}
	home, homeMounts := filepath.Join(scratch, "home"), filepath.Join(scratch, "home-mounts")
	fixed := namespaceScratch(t, filepath.Join(RolePrivateDir, shimwire.GenerationDir(9), ompsessions.SocketName))
	for _, dir := range []string{filepath.Join(fixed, RoleGHDir), filepath.Join(fixed, RolePrivateDir), filepath.Join(fixed, RoleStateDir),
		filepath.Join(fixed, RoleAgentSecretsDir), home, homeMounts} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	useRoleLayout(t, home, homeMounts, fixed)
	r := newWriterRig(t, database, dialer)
	t.Cleanup(r.m.stopActive)

	provider := httptest.NewServer(http.HandlerFunc(liveMessages))
	t.Cleanup(provider.Close)
	config := filepath.Join(scratch, "config")
	mcp, prompt := filepath.Join(scratch, "mcp.json"), filepath.Join(scratch, "prompt.md")
	for path, body := range map[string]string{mcp: `{"mcpServers":{}}`, prompt: "You are a Legion phase worker under the writer proxy's live row.\n"} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	session := claudelaunch.NewSessionID()
	journalPath := claudelaunch.JournalPath(config, session)
	start := func(generation uint64, resume string) {
		t.Helper()
		argv := claudelaunch.Argv(claudelaunch.Paths{Legion: legion, Claude: claudeCode, PluginDir: filepath.Join(scratch, "plugins")},
			claudelaunch.Args{Role: claim.RoleImplementer, MCPConfig: mcp, Session: session, Resume: resume != "", PromptFile: prompt, Model: "claude-sonnet-4-5"})
		for at := slices.Index(argv, "--plugin-dir"); at >= 0; at = slices.Index(argv, "--plugin-dir") {
			argv = slices.Delete(argv, at, at+2)
		}
		plan, err := json.Marshal(peerPlan{End: reentryEnd(t), Agent: append([]string{
			"/bin/sh", "-c", `exec "$@"`, "legion-start", "/bin/sh", "-c", `exec "$@"`, "legion-claude-plugins"}, argv...)})
		if err != nil {
			t.Fatal(err)
		}
		env := append(claudelaunch.Environment(config), peerPlanEnv+"="+string(plan),
			claudelaunch.SessionVariable+"="+session, claudelaunch.SaveGateVariable+"=1",
			ompsessions.StorageVariable+"="+ompsessions.SQLStorage,
			ompsessions.DSNFileVariable+"="+filepath.Join(generationDir(filepath.Join(fixed, RolePrivateDir), generation), ompsessions.DSNFileName),
			"TMPDIR=/tmp", "SHELL=/bin/bash", "TERM=dumb", "LEGION_ROLE=implementer", "LEGION_ISSUE=LIVE-1", "DISPATCH_URL=",
			"ANTHROPIC_BASE_URL="+provider.URL, liveKeyVariable+"=DUMMY_LOCAL_ONLY",
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_RESUME_INTERRUPTED_TURN=0")
		command := shimwire.LauncherStart{ID: fmt.Sprintf("start-%d", generation), Generation: generation,
			Argv: []string{exe, shimArgument}, Env: env, ResumeFile: resume, AgentExecutable: legion}
		if got := r.m.start(context.Background(), command, startMark{}); !got.OK {
			t.Fatalf("start of generation %d = %#v; the launcher's log: %s", generation, got, r.log.String())
		}
	}
	roleTmp := filepath.Join(r.rolesDir, RoleHomesDir, "tester", "tmp")
	inbox := func() string {
		t.Helper()
		var found string
		if !testwait.Holds(beforeDeadline(t), testwait.Poll, func() bool {
			matches, _ := filepath.Glob(filepath.Join(roleTmp, "legion-claude-*", "inbox.sock"))
			if len(matches) == 1 {
				found = matches[0]
			}
			return found != ""
		}) {
			t.Fatalf("the bridge opened no inbox under %s; the launcher's log: %s", roleTmp, r.log.String())
		}
		// The inbox's path under the roles directory can be longer than a socket path holds.
		short := filepath.Join(testtmp.Dir(t, filepath.Join("i", "inbox.sock")), "i")
		if err := os.Symlink(filepath.Dir(found), short); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(short, "inbox.sock")
	}
	uuid, message := claudelaunch.NewSessionID(), claudelaunch.NewSessionID()
	frame := map[string]any{"id": "delivery-" + uuid, "uuid": uuid, "message": message, "content": "LIVE_" + strings.ReplaceAll(uuid, "-", ""), "take_receipts": true}

	start(1, "")
	socket := inbox()
	requirePinnedBridge(t, r, legion, claudeCode)
	answer := liveInboxRound(t, socket, frame)
	t.Logf("generation 1: the Send %s was answered %v", uuid, answer)
	if !liveTaken(answer) {
		t.Fatalf("the Send was answered %v; want it taken; the launcher's log: %s", answer, r.log.String())
	}
	receipts := liveInboxOpen(t, socket, map[string]any{"kind": "receipts", "id": "live-receipts"})
	settled := receipts.read(t)
	t.Logf("generation 1: the receipts connection read %v", settled)
	if want := map[string]any{"kind": "settled", "id": frame["id"], "uuid": uuid}; !mapsEqual(settled, want) {
		t.Fatalf("the receipts connection read %v; want %v; the launcher's log: %s", settled, want, r.log.String())
	}
	receipts.send(t, map[string]any{"kind": "ack", "id": frame["id"], "uuid": uuid, "of": "settled"})
	row := liveRowHolds(t, dsn, journalPath, func(records []map[string]any) bool {
		return liveHas(records, "take", uuid) && liveHas(records, "ack", uuid)
	})
	receipts.close()
	t.Logf("generation 1: the journal's row, read from the database: %s", row)
	transcripts, _ := filepath.Glob(filepath.Join(config, "projects", "*", session+".jsonl"))
	if len(transcripts) != 1 {
		t.Fatalf("Claude Code wrote the transcripts %q; want one", transcripts)
	}

	r.m.stopActive()
	if !testwait.Holds(beforeDeadline(t), testwait.Poll, func() bool {
		r.m.mu.Lock()
		defer r.m.mu.Unlock()
		return r.m.child == nil
	}) {
		t.Fatal("generation 1 did not end")
	}
	if err := os.RemoveAll(config); err != nil {
		t.Fatal(err)
	}
	left, _ := filepath.Glob(filepath.Join(roleTmp, "legion-claude-*"))
	for _, dir := range left {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	dialsBefore := dialer.dials()
	start(2, transcripts[0])
	if _, err := os.Stat(transcripts[0]); err != nil {
		t.Fatalf("the restart's launcher restored no transcript: %v; the launcher's log: %s", err, r.log.String())
	}
	socket = inbox()
	requirePinnedBridge(t, r, legion, claudeCode)
	answer = liveInboxRound(t, socket, frame)
	t.Logf("generation 2: the same Send given again was answered %v; the fake dialer saw %d dials before the restart and %d now", answer, dialsBefore, dialer.dials())
	if answer["ok"] != true {
		t.Fatalf("the Send given again after its durable settled ack was answered %v; want taken at once; the launcher's log: %s", answer, r.log.String())
	}
	if dials := dialer.dials(); dials <= dialsBefore {
		t.Errorf("the fake dialer saw %d dials before the restart and %d after it; want the restore's and the journal's", dialsBefore, dials)
	}
	last, ackSeq := 0.0, 0.0
	for _, record := range liveRecords(row) {
		if seq, ok := record["seq"].(float64); ok {
			last = max(last, seq)
			if record["kind"] == "ack" && record["of"] == "settled" && record["uuid"] == uuid {
				ackSeq = max(ackSeq, seq)
			}
		}
	}
	if ackSeq == 0 {
		t.Fatalf("generation 1 saved no settled ack: %s", row)
	}
	final := liveRowHolds(t, dsn, journalPath, func([]map[string]any) bool { return true })
	t.Logf("generation 2: the journal's row: %s", final)
	for _, record := range liveRecords(final) {
		if seq, _ := record["seq"].(float64); record["kind"] == "handover" && record["uuid"] == uuid && seq > last {
			t.Errorf("the restart handed the Send over again (%v); the journal's row: %s", record, final)
		}
		if seq, _ := record["seq"].(float64); record["kind"] == "owed" && record["uuid"] == uuid && seq > ackSeq {
			t.Errorf("the redelivery owes a second settled line after ack seq %.0f (%v); the journal's row: %s", ackSeq, record, final)
		}
	}
	receipts = liveInboxOpen(t, socket, map[string]any{"kind": "receipts", "id": "after-the-durable-ack"})
	defer receipts.close()
	if err := receipts.conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if line, err := receipts.reader.ReadBytes('\n'); err == nil {
		t.Errorf("the redelivery sent a second receipts line after its durable settled ack: %s", line)
	} else if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
		t.Fatalf("reading receipts after the durable ack: %v", err)
	}
	log := r.log.String()
	if strings.Contains(log, "refused a connection") {
		t.Errorf("the proxy refused a connection: %s", log)
	}
	t.Logf("the launcher's log, which holds the proxy's lines and the bridge's own:\n%s", log)
}

// requirePinnedBridge holds the running generation's process tree to the daemon's shape, as the
// launcher's process table reads it: the role-init's shim has the bridge as its direct child,
// running the executable the start names, and Claude Code runs under the bridge.
func requirePinnedBridge(t *testing.T, r *writerRig, legion, claudeCode string) {
	t.Helper()
	r.m.mu.Lock()
	roleInit := r.m.child.pid
	r.m.mu.Unlock()
	var bridge *memoryguard.Process
	var claude bool
	if !testwait.Holds(beforeDeadline(t), testwait.Poll, func() bool {
		table, err := memoryguard.Scan("/proc")
		if err != nil {
			t.Fatal(err)
		}
		init, ok := table.Get(roleInit)
		if !ok {
			return false
		}
		shim := roleShim(table, init, mustLauncherExecutable(t))
		if shim == nil {
			return false
		}
		bridge = roleAgent(table, shim, legion)
		if bridge == nil {
			return false
		}
		for _, child := range table.Children(bridge.PID) {
			claude = claude || child.Exe == claudeCode
		}
		return claude
	}) {
		t.Fatalf("the shim has no direct child running %s (%v) with Claude Code %s under it; the launcher's log: %s", legion, bridge, claudeCode, r.log.String())
	}
	t.Logf("role-init pid %d: the shim's direct child pid %d runs %s, with Claude Code under it", roleInit, bridge.PID, bridge.Exe)
}

func mustLauncherExecutable(t *testing.T) string {
	t.Helper()
	exe, err := launcherExecutable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// liveInbox is one connection to the bridge's inbox, as claude-envoy opens one: a first line, then
// newline-delimited JSON both ways.
type liveInbox struct {
	conn   net.Conn
	reader *bufio.Reader
}

func liveInboxOpen(t *testing.T, socket string, first map[string]any) *liveInbox {
	t.Helper()
	conn, err := net.DialTimeout("unix", socket, beforeDeadline(t))
	if err != nil {
		t.Fatal(err)
	}
	c := &liveInbox{conn: conn, reader: bufio.NewReader(conn)}
	c.send(t, first)
	return c
}

func (c *liveInbox) send(t *testing.T, value map[string]any) {
	t.Helper()
	line, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.conn.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

func (c *liveInbox) read(t *testing.T) map[string]any {
	t.Helper()
	if err := c.conn.SetReadDeadline(time.Now().Add(beforeDeadline(t))); err != nil {
		t.Fatal(err)
	}
	line, err := c.reader.ReadBytes('\n')
	if err != nil {
		t.Fatalf("the inbox answered nothing: %v", err)
	}
	var value map[string]any
	if err := json.Unmarshal(line, &value); err != nil {
		t.Fatalf("the inbox answered %q: %v", line, err)
	}
	return value
}

func (c *liveInbox) close() { _ = c.conn.Close() }

// liveInboxRound delivers frame on a connection of its own and answers the bridge's answer.
func liveInboxRound(t *testing.T, socket string, frame map[string]any) map[string]any {
	t.Helper()
	c := liveInboxOpen(t, socket, frame)
	defer c.close()
	return c.read(t)
}

// liveTaken is whether answer takes a person's Send: taken, or taken while no sync of the
// transcript covers its row yet.
func liveTaken(answer map[string]any) bool {
	return answer["ok"] == true || answer["code"] == "take_unrecorded"
}

func mapsEqual(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range b {
		if a[k] != v {
			return false
		}
	}
	return true
}

// liveRecords is each whole record of a journal.
func liveRecords(data []byte) []map[string]any {
	var records []map[string]any
	for _, line := range bytes.SplitAfter(data, []byte("\n")) {
		var record map[string]any
		if bytes.HasSuffix(line, []byte("\n")) && json.Unmarshal(line, &record) == nil {
			records = append(records, record)
		}
	}
	return records
}

func liveHas(records []map[string]any, kind, uuid string) bool {
	return slices.ContainsFunc(records, func(record map[string]any) bool { return record["kind"] == kind && record["uuid"] == uuid })
}

// liveRowHolds waits until the session table's row of the journal at path, read straight from the
// test's database, holds what ok asks, and answers it.
func liveRowHolds(t *testing.T, dsn, path string, ok func([]map[string]any) bool) []byte {
	t.Helper()
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte(dsn), 0o600); err != nil {
		t.Fatal(err)
	}
	conn, err := ompsessions.Connect(context.Background(), file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var row []byte
	if !testwait.Holds(beforeDeadline(t), 50*time.Millisecond, func() bool {
		content, found, err := ompsessions.Read(context.Background(), conn, path)
		if err != nil {
			t.Fatal(err)
		}
		row = content
		return found && ok(liveRecords(content))
	}) {
		t.Fatalf("the journal's row at %s holds %q", path, row)
	}
	return row
}

// liveMessages is a Messages API that answers every model request with one text block and the end
// of the turn, a token count with a count, and anything else with an empty object, as the crash
// fixture's provider does (scripts/e2e/claude-crash-recovery/fixture.py).
func liveMessages(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	path := r.URL.Path
	reply := func(contentType string, body []byte) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body)
	}
	switch {
	case r.Method == http.MethodGet && path == "/v1/me":
		reply("application/json", []byte(`{"id":"live-account"}`))
		return
	case r.Method == http.MethodGet:
		reply("application/json", []byte(`{"data":[]}`))
		return
	case strings.Contains(path, "count_tokens"):
		reply("application/json", []byte(`{"input_tokens":100}`))
		return
	case !strings.HasSuffix(path, "/v1/messages"):
		reply("application/json", []byte(`{}`))
		return
	}
	var body struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(raw, &body)
	message := map[string]any{"id": "msg_live", "type": "message", "role": "assistant", "model": body.Model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 100, "output_tokens": 0}}
	if !body.Stream {
		message["content"] = []any{map[string]any{"type": "text", "text": "LIVE_ACK"}}
		message["stop_reason"] = "end_turn"
		answer, _ := json.Marshal(message)
		reply("application/json", answer)
		return
	}
	var stream bytes.Buffer
	for _, event := range []struct {
		name  string
		value any
	}{
		{"message_start", map[string]any{"type": "message_start", "message": message}},
		{"content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "LIVE_ACK"}}},
		{"content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}},
		{"message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 10}}},
		{"message_stop", map[string]any{"type": "message_stop"}},
	} {
		data, _ := json.Marshal(event.value)
		fmt.Fprintf(&stream, "event: %s\ndata: %s\n\n", event.name, data)
	}
	reply("text/event-stream", stream.Bytes())
}
