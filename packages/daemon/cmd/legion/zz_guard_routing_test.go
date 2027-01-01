//go:build codex_guard_routing

package main

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

const guardRoleFixture = `
import { writeFileSync } from "node:fs";
import { createInterface } from "node:readline";
const mode = process.argv[2] ?? "";
if (mode === "register") {
  const claimFile = process.env.LEGION_CODEX_CLAIM_FILE;
  if (claimFile) writeFileSync(claimFile, "guard-fixture-claim\n", { mode: 0o600 });
} else if (mode === "lifecycle") {
  process.stdout.write("ready\n");
  for await (const _ of createInterface({ input: process.stdin })) process.stdout.write("handled\n");
} else if (mode === "control") {
  // no-op
} else {
  process.exit(0);
}
`

var agentIDGuardRE = regexp.MustCompile(
	`(?m)^\s*if\s*\(\s*typeof\s+agentId\s*===?\s*"string"\s*&&\s*agentId\s*!==?\s*""\s*\)\s*return\s+false;?\s*$`,
)

var transcriptPathGuardRE = regexp.MustCompile(
	`return\s+rolloutThreadId\s*\(\s*rollout\s*\)\s*===?\s*sessionId\.toLowerCase\s*\(\s*\)\s*;?`,
)

const (
	rootProbeToken      = "GUARD_ROOT_PROBE_OK"
	childProbeToken     = "GUARD_CHILD_PROBE_OK"
	postchildProbeToken = "GUARD_POSTCHILD_PROBE_OK"
)

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func inboxItemName() string {
	return fmt.Sprintf("%015d", time.Now().UnixMilli()) + "-" + randomHex(4) + ".json"
}

func unpackBuiltPlugin(t *testing.T, tarPath, destRoot string) string {
	t.Helper()
	pluginDir := filepath.Join(destRoot, "plugins")
	f, err := os.Open(tarPath)
	if err != nil {
		t.Fatalf("open built tar: %v", err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read tar: %v", err)
		}
		target := filepath.Join(pluginDir, hdr.Name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				t.Fatal(err)
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				t.Fatal(err)
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)|0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(out, tr); err != nil {
				_ = out.Close()
				t.Fatal(err)
			}
			_ = out.Close()
		}
	}
	hookBundle := filepath.Join(pluginDir, "dist", "codex-tool-hook.js")
	if info, err := os.Stat(hookBundle); err != nil || info.Size() == 0 {
		t.Fatalf("built tar did not contain dist/codex-tool-hook.js (stat=%v, err=%v)", info, err)
	}
	channelServer := filepath.Join(pluginDir, "dist", "envoy-channel.js")
	if info, err := os.Stat(channelServer); err != nil || info.Size() == 0 {
		t.Fatalf("built tar did not contain dist/envoy-channel.js (stat=%v, err=%v)", info, err)
	}
	repoRoot := testcheckout.RepositoryRoot(t)
	codexSrc := filepath.Join(repoRoot, "packages", "claude-envoy", "codex")
	for _, rel := range []string{
		filepath.Join(".codex-plugin", "plugin.json"),
		filepath.Join("hooks", "hooks.json"),
	} {
		src := filepath.Join(codexSrc, rel)
		dst := filepath.Join(pluginDir, rel)
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return pluginDir
}

func instrumentHooksForProbe(t *testing.T, pluginDir, probePath string) {
	t.Helper()
	repoRoot := testcheckout.RepositoryRoot(t)
	srcHooks := filepath.Join(repoRoot, "packages", "claude-envoy", "codex", "hooks", "hooks.json")
	hooksPath := filepath.Join(pluginDir, "hooks", "hooks.json")
	hooksData, err := os.ReadFile(srcHooks)
	if err != nil {
		t.Fatalf("read source hooks.json: %v", err)
	}
	const originalCmd = `bun --no-env-file --config=/dev/null "${PLUGIN_ROOT}/dist/codex-tool-hook.js"`
	q := func(p string) string {
		return "'" + strings.ReplaceAll(p, "'", `'"'"'`) + "'"
	}
	qp := q(probePath)
	qd := q(probePath + ".diag")
	qs := q(probePath + ".diag.js")
	instrumentedCmd := strings.Join([]string{
		`printf '%s' "$PLUGIN_DATA" > ` + qp + ` 2>/dev/null`,
		`_in=` + qp + `.in.$$`,
		`_out=` + qp + `.out.$$`,
		`_err=` + qp + `.err.$$`,
		`_pre=` + qp + `.pre.$$`,
		`cat > "$_in"`,
		`bun ` + qs + ` pre "$_in" > "$_pre" 2>/dev/null`,
		originalCmd + ` < "$_in" > "$_out" 2>"$_err"`,
		`_rc=$?`,
		`cat "$_out"`,
		`cat "$_err" >&2`,
		`bun ` + qs + ` post "$_in" "$_out" "$_err" "$_pre" "$_rc" >> ` + qd + ` 2>/dev/null`,
		`rm -f "$_in" "$_out" "$_err" "$_pre"`,
		`exit "$_rc"`,
	}, "; ")
	serializedOrig, _ := json.Marshal(originalCmd)
	serializedInst, _ := json.Marshal(instrumentedCmd)
	raw := string(hooksData)
	count := strings.Count(raw, string(serializedOrig))
	if count != 1 {
		t.Fatalf("hooks.json: expected exactly 1 PostToolUse command to instrument, found %d", count)
	}
	raw = strings.Replace(raw, string(serializedOrig), string(serializedInst), 1)
	var check json.RawMessage
	if err := json.Unmarshal([]byte(raw), &check); err != nil {
		t.Fatalf("hooks.json is not valid JSON after instrumentation: %v", err)
	}
	if err := os.WriteFile(hooksPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write instrumented hooks.json: %v", err)
	}
}

func stripChannelServer(t *testing.T, pluginDir string) {
	t.Helper()
	hooksPath := filepath.Join(pluginDir, "hooks", "hooks.json")
	data, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatalf("read hooks.json for strip: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse hooks.json: %v", err)
	}
	var hooks map[string]json.RawMessage
	if err := json.Unmarshal(doc["hooks"], &hooks); err != nil {
		t.Fatalf("parse hooks field: %v", err)
	}
	var groups []json.RawMessage
	if err := json.Unmarshal(hooks["SessionStart"], &groups); err != nil {
		t.Fatalf("parse SessionStart: %v", err)
	}
	const marker = "codex-hook.js"
	var kept []json.RawMessage
	for _, group := range groups {
		var g struct {
			Hooks []json.RawMessage `json:"hooks"`
		}
		if err := json.Unmarshal(group, &g); err != nil {
			kept = append(kept, group)
			continue
		}
		var keptHooks []json.RawMessage
		for _, entry := range g.Hooks {
			var hook struct {
				Command string `json:"command"`
			}
			if err := json.Unmarshal(entry, &hook); err != nil {
				keptHooks = append(keptHooks, entry)
				continue
			}
			if strings.Contains(hook.Command, marker) && strings.Contains(hook.Command, "session-start") {
				t.Logf("stripped SessionStart hook: %s", hook.Command)
				continue
			}
			keptHooks = append(keptHooks, entry)
		}
		if len(keptHooks) > 0 {
			keptJSON, _ := json.Marshal(map[string]any{"hooks": keptHooks})
			kept = append(kept, json.RawMessage(keptJSON))
		}
	}
	keptGroups, _ := json.Marshal(kept)
	hooks["SessionStart"] = keptGroups
	hooksJSON, _ := json.Marshal(hooks)
	doc["hooks"] = hooksJSON
	out, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(hooksPath, out, 0o600); err != nil {
		t.Fatalf("write stripped hooks.json: %v", err)
	}
}

func writeDiagScript(t *testing.T, probePath, sessionID, canary string) {
	t.Helper()
	sid, _ := json.Marshal(sessionID)
	can, _ := json.Marshal(canary)
	canaryFile, _ := json.Marshal(probePath + ".canary")
	script := fmt.Sprintf(`const { basename, join } = require("path");
const fs = require("fs");
const phase = process.argv[2]; // "pre" or "post"
const parentSID = %s;
const canaryStr = %s;
const canaryNameFile = %s;

function pluginData() {
  return process.env.PLUGIN_DATA || process.env.CLAUDE_PLUGIN_DATA || "";
}
function inboxWaitingDir(sid) {
  const pd = pluginData();
  if (!pd || !sid) return "";
  return join(pd, "codex-inbox", encodeURIComponent(sid), "waiting");
}
function inboxTakenDir(sid) {
  const pd = pluginData();
  if (!pd || !sid) return "";
  return join(pd, "codex-inbox", encodeURIComponent(sid), "taken");
}
function inboxQueuedDir(sid) {
  const pd = pluginData();
  if (!pd || !sid) return "";
  return join(pd, "codex-inbox", encodeURIComponent(sid), "queued");
}
function readCanaryName() {
  try { return fs.readFileSync(canaryNameFile, "utf8").trim(); } catch { return ""; }
}
function probeInbox(sid) {
  const wdir = inboxWaitingDir(sid);
  const name = readCanaryName();
  if (!wdir) return { dir_class: pluginData() ? "no_session" : "no_plugin_data", count: 0, canary_found: false, other_items: 0 };
  let entries;
  try { entries = fs.readdirSync(wdir).filter(n => n.endsWith(".json")); }
  catch (e) {
    if (e.code === "ENOENT") return { dir_class: "enoent", count: 0, canary_found: false, other_items: 0 };
    if (e.code === "EACCES") return { dir_class: "eacces", count: 0, canary_found: false, other_items: 0 };
    return { dir_class: "io_" + (e.code || "unknown"), count: 0, canary_found: false, other_items: 0 };
  }
  const found = name !== "" && entries.includes(name);
  return { dir_class: "ok", count: entries.length, canary_found: found, other_items: entries.length - (found ? 1 : 0) };
}
function probeTaken(sid) {
  const tdir = inboxTakenDir(sid);
  const name = readCanaryName();
  if (!tdir || !name) return false;
  try { fs.accessSync(join(tdir, name)); return true; } catch { return false; }
}
function probeQueued(sid) {
  const qdir = inboxQueuedDir(sid);
  const name = readCanaryName();
  if (!qdir || !name) return false;
  try { fs.accessSync(join(qdir, name)); return true; } catch { return false; }
}

const UUID = "[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}";
const ROLLOUT_FILE_NAME = new RegExp(
  `+"`"+`^rollout-(\\d{4})-(\\d{2})-(\\d{2})T(\\d{2})-(\\d{2})-(\\d{2})-(${UUID})(?:_${UUID})?\\.jsonl(?:\\.zst)?$`+"`"+`
);
function rolloutThreadId(tp) {
  if (typeof tp !== "string") return undefined;
  const m = ROLLOUT_FILE_NAME.exec(basename(tp));
  if (!m) return undefined;
  const [, yr, mo, dy, hr, mi, se, thread] = m;
  const date = new Date(0);
  date.setUTCFullYear(Number(yr), Number(mo) - 1, Number(dy));
  const valid =
    date.getUTCMonth() === Number(mo) - 1 &&
    date.getUTCDate() === Number(dy) &&
    Number(hr) < 24 && Number(mi) < 60 && Number(se) < 60;
  return valid ? thread.toLowerCase() : undefined;
}

if (phase === "pre") {
  const inp = JSON.parse(fs.readFileSync(process.argv[3], "utf8"));
  const sid = typeof inp.session_id === "string" ? inp.session_id : "";
  const result = probeInbox(sid);
  process.stdout.write(JSON.stringify(result) + "\n");
} else {
  const inp = JSON.parse(fs.readFileSync(process.argv[3], "utf8"));
  const out = fs.readFileSync(process.argv[4], "utf8");
  let hookStderr = "";
  try { hookStderr = fs.readFileSync(process.argv[5], "utf8"); } catch {}
  let pre = { dir_class: "missing", count: 0, canary_found: false, other_items: 0 };
  try { pre = JSON.parse(fs.readFileSync(process.argv[6], "utf8").trim()); } catch {}
  const rc = parseInt(process.argv[7], 10);
  const sid = typeof inp.session_id === "string" ? inp.session_id : "";
  const threadFromPath = rolloutThreadId(inp.transcript_path);
  const post = probeInbox(sid);
  const canaryInTaken = probeTaken(sid);
  const canaryInQueued = probeQueued(sid);
  let stderrClass = "none";
  if (hookStderr.length > 0) {
    if (hookStderr.includes("no current parent role receipt")) stderrClass = "no_role_receipt";
    else if (hookStderr.includes("thread marker")) stderrClass = "enoent_marker";
    else if (hookStderr.includes("role receipt") || hookStderr.includes("Codex role receipt")) stderrClass = "enoent_role";
    else if (hookStderr.includes("hook context") && hookStderr.includes("not kept")) stderrClass = "enoent_context";
    else if (hookStderr.includes("phase-inputs") || hookStderr.includes("phase_input")) stderrClass = "enoent_phase";
    else if (hookStderr.includes("ENOENT")) stderrClass = "enoent";
    else if (hookStderr.includes("EACCES")) stderrClass = "eacces";
    else if (hookStderr.toLowerCase().includes("error")) stderrClass = "other_error";
    else stderrClass = "info";
  }
  const d = {
    agent_id_nonempty: typeof inp.agent_id === "string" && inp.agent_id !== "",
    session_is_parent: sid === parentSID,
    rollout_thread_matches: threadFromPath === parentSID.toLowerCase(),
    rollout_thread_valid: threadFromPath !== undefined,
    canary_in_output: out.includes(canaryStr),
    tool_name: typeof inp.tool_name === "string" ? inp.tool_name : "",
    exit: rc,
    stderr_class: stderrClass,
    sid_encoded_differs: encodeURIComponent(sid) !== sid,
    pre_class: pre.dir_class,
    pre_count: pre.count,
    pre_canary: pre.canary_found,
    pre_other: pre.other_items,
    post_class: post.dir_class,
    post_count: post.count,
    post_canary: post.canary_found,
    post_other: post.other_items,
    canary_in_taken: canaryInTaken,
    canary_in_queued: canaryInQueued,
    has_plugin_data: pluginData().length > 0,
  };
  process.stdout.write(JSON.stringify(d) + "\n");
}
`, string(sid), string(can), string(canaryFile))
	if err := os.WriteFile(probePath+".diag.js", []byte(script), 0o600); err != nil {
		t.Fatalf("write diag script: %v", err)
	}
}

type diagEntry struct {
	AgentIDNonempty    bool   `json:"agent_id_nonempty"`
	SessionIsParent    bool   `json:"session_is_parent"`
	RolloutThreadMatch bool   `json:"rollout_thread_matches"`
	RolloutThreadValid bool   `json:"rollout_thread_valid"`
	CanaryInOutput     bool   `json:"canary_in_output"`
	ToolName           string `json:"tool_name"`
	Exit               int    `json:"exit"`
	StderrClass        string `json:"stderr_class"`
	SidEncodedDiffers  bool   `json:"sid_encoded_differs"`
	PreClass           string `json:"pre_class"`
	PreCount           int    `json:"pre_count"`
	PreCanary          bool   `json:"pre_canary"`
	PreOther           int    `json:"pre_other"`
	PostClass          string `json:"post_class"`
	PostCount          int    `json:"post_count"`
	PostCanary         bool   `json:"post_canary"`
	PostOther          int    `json:"post_other"`
	CanaryInTaken      bool   `json:"canary_in_taken"`
	CanaryInQueued     bool   `json:"canary_in_queued"`
	HasPluginData      bool   `json:"has_plugin_data"`
}

func parseDiag(t *testing.T, probePath string) []diagEntry {
	t.Helper()
	data, err := os.ReadFile(probePath + ".diag")
	if err != nil {
		t.Logf("no diagnostic file: %v", err)
		return nil
	}
	var entries []diagEntry
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var e diagEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Errorf("bad diag line: %v", err)
			continue
		}
		entries = append(entries, e)
	}
	return entries
}

func validateDelivery(seq []int) (int, string) {
	if len(seq) == 0 {
		return 0, ""
	}
	deliveries := 0
	for i, cur := range seq {
		if cur < 0 {
			return -1, fmt.Sprintf("request %d: negative count %d", i, cur)
		}
		if cur > 1 {
			return -1, fmt.Sprintf("request %d: duplicate payload (count=%d)", i, cur)
		}
		if i == 0 {
			if cur == 1 {
				return -1, "request 0: payload present before any delivery"
			}
			continue
		}
		prev := seq[i-1]
		switch {
		case prev == 0 && cur == 1:
			deliveries++
			if deliveries > 1 {
				return -1, fmt.Sprintf("request %d: second delivery", i)
			}
		case prev == 1 && cur == 0:
			return -1, fmt.Sprintf("request %d: payload disappeared", i)
		case prev == 0 && cur == 0:
		case prev == 1 && cur == 1:
		}
	}
	return deliveries, ""
}

func TestDeliverySeqValidation(t *testing.T) {
	tests := []struct {
		name       string
		seq        []int
		wantCount  int
		wantReject bool
	}{
		{name: "empty", seq: nil, wantCount: 0},
		{name: "no_delivery", seq: []int{0, 0, 0}, wantCount: 0},
		{name: "single_delivery", seq: []int{0, 1, 1}, wantCount: 1},
		{name: "carried_history", seq: []int{0, 1, 1, 1}, wantCount: 1},
		{name: "duplicate_in_request", seq: []int{0, 2, 2}, wantCount: -1, wantReject: true},
		{name: "pre_existing", seq: []int{1, 1, 1}, wantCount: -1, wantReject: true},
		{name: "payload_disappears", seq: []int{0, 1, 0}, wantCount: -1, wantReject: true},
		{name: "second_delivery", seq: []int{0, 1, 0, 1}, wantCount: -1, wantReject: true},
		{name: "triple_copy", seq: []int{0, 3, 3}, wantCount: -1, wantReject: true},
		{name: "negative_count", seq: []int{0, -1}, wantCount: -1, wantReject: true},
		{name: "late_delivery", seq: []int{0, 0, 1}, wantCount: 1},
		{name: "immediate_delivery", seq: []int{0, 1}, wantCount: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := validateDelivery(tt.seq)
			if got != tt.wantCount {
				t.Errorf("validateDelivery(%v) = %d, want %d (reason: %s)", tt.seq, got, tt.wantCount, reason)
			}
			if tt.wantReject && reason == "" {
				t.Errorf("validateDelivery(%v) accepted but should reject", tt.seq)
			}
			if !tt.wantReject && reason != "" {
				t.Errorf("validateDelivery(%v) rejected: %s", tt.seq, reason)
			}
		})
	}
}

func copyPlugin(t *testing.T, srcPlugin, destDir string) string {
	t.Helper()
	if err := filepath.WalkDir(srcPlugin, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(srcPlugin, path)
		target := filepath.Join(destDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	}); err != nil {
		t.Fatalf("copy plugin: %v", err)
	}
	return destDir
}

func createPreFixMutant(t *testing.T, srcPlugin, destRoot string) string {
	t.Helper()
	mutantDir := copyPlugin(t, srcPlugin, filepath.Join(destRoot, "prefix-plugins"))
	hookPath := filepath.Join(mutantDir, "dist", "codex-tool-hook.js")
	hookData, err := os.ReadFile(hookPath)
	if err != nil {
		t.Fatal(err)
	}
	agentMatches := agentIDGuardRE.FindAllIndex(hookData, -1)
	if len(agentMatches) != 1 {
		t.Fatalf("expected exactly 1 agent_id guard, found %d", len(agentMatches))
	}
	mutantData := agentIDGuardRE.ReplaceAll(hookData, []byte("/* AGENT_ID GUARD REMOVED */"))
	tpMatches := transcriptPathGuardRE.FindAllIndex(mutantData, -1)
	if len(tpMatches) != 1 {
		t.Fatalf("expected exactly 1 transcript_path guard, found %d", len(tpMatches))
	}
	mutantData = transcriptPathGuardRE.ReplaceAll(mutantData, []byte("return true; /* TRANSCRIPT_PATH GUARD REMOVED */"))
	if err := os.WriteFile(hookPath, mutantData, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("pre-fix mutant: removed agent_id guard (%d-%d) and transcript_path guard (%d-%d) from %d bytes",
		agentMatches[0][0], agentMatches[0][1], tpMatches[0][0], tpMatches[0][1], len(hookData))
	return mutantDir
}

func startGuardListener(t *testing.T) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/oauth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "guard-access", "token_type": "DPoP", "expires_in": 600,
			})
		case "/legion/v1/claims/register":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"claimToken": "guard-claim", "tree": "GUARD-1", "issue": "GUARD-1",
				"role": "implementer", "generation": 1, "secret": "guard-secret", "promptAgents": []any{},
			})
		case "/legion/v1/claims/ready":
			w.WriteHeader(204)
		case "/legion/v1/claims/owed":
			_ = json.NewEncoder(w).Encode(map[string]any{"owes": false, "work": ""})
		case "/legion/v1/claims/task":
			_ = json.NewEncoder(w).Encode(map[string]any{"task": ""})
		default:
			_, _ = w.Write([]byte("{}"))
		}
	}))
	t.Cleanup(listener.Close)
	return listener.URL
}

func locateBuiltTar(t *testing.T) string {
	t.Helper()
	envPath := os.Getenv("LEGION_TEST_CLAUDE_ENVOY_BUILT")
	if envPath == "" {
		t.Fatal("LEGION_TEST_CLAUDE_ENVOY_BUILT is required")
	}
	if !filepath.IsAbs(envPath) {
		if srcDir := os.Getenv("TEST_SRCDIR"); srcDir != "" {
			envPath = filepath.Join(srcDir, envPath)
		}
	}
	tarPath := filepath.Join(envPath, "claude-envoy-built.tar")
	if _, err := os.Stat(tarPath); err == nil {
		return tarPath
	}
	if _, err := os.Stat(envPath); err == nil {
		return envPath
	}
	t.Fatalf("LEGION_TEST_CLAUDE_ENVOY_BUILT=%s: tar not found", envPath)
	return ""
}

func testGuardRouting(t *testing.T, pluginDir string, expectHelperSees bool) {
	codex, bun := codexFixturePrograms(t)
	root, write := codexFixtureRoot(t)
	workspace := filepath.Join(root, "repo")
	write("repo/README.md", "fixture\n", 0o600)

	ctx, cancel := context.WithTimeout(t.Context(), testwait.Bounded(t, time.Minute, 10*time.Second))
	defer cancel()

	if gitOut, err := exec.CommandContext(ctx, "git", "init", "-q", workspace).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, gitOut)
	}
	roleEntry := write("role-fixture.js", guardRoleFixture, 0o600)
	gateway := write("gateway/token", "fixture-gateway\n", 0o600)
	prompt := write("instructions.md", "Use the scripted fixture tools.\n", 0o600)
	listener := startGuardListener(t)

	const payload = "guard-proof-canary"
	var canaryName string

	var mu sync.Mutex
	childToolStarted := make(chan struct{}, 1)
	parentSpawnReturned := make(chan struct{})
	noteParentSpawnReturned := sync.OnceFunc(func() { close(parentSpawnReturned) })
	messageInjected := make(chan struct{})
	postChildPhase := false
	var helperPayloadSeq []int
	var rootPayloadSeq []int
	helperRequests := 0
	rootPostToolReqs := 0
	childFollowupHasOutput := false
	postchildProbeReceived := false

	countPayload := func(body fixtureModelRequest) int {
		count := 0
		for _, input := range body.Input {
			count += strings.Count(string(input.Content), payload)
		}
		return count
	}

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body fixtureModelRequest
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || req.URL.Path != "/v1/responses" {
			http.Error(w, "bad", 400)
			return
		}
		var latest string
		for _, input := range body.Input {
			if input.Role == "user" {
				latest = string(input.Content)
			}
		}
		var item map[string]any
		switch {
		case body.agentMessage("/root", "/root/fixture_child", "tv-child"):
			mu.Lock()
			helperRequests++
			reqNum := helperRequests
			helperPayloadSeq = append(helperPayloadSeq, countPayload(body))
			mu.Unlock()
			if reqNum == 1 {
				select {
				case childToolStarted <- struct{}{}:
				default:
				}
				select {
				case <-messageInjected:
				case <-ctx.Done():
					t.Error("context cancelled waiting for injection in child handler")
				}
				item = codexFixtureCall(body, "child_send", "exec_command", "exec_command",
					map[string]any{"cmd": "echo " + childProbeToken, "workdir": workspace})
				if item == nil {
					t.Error("child first request: no callable tool")
					item = fixtureAssistant(fixtureChildAnswer)
				}
			} else {
				out := body.output("child_send")
				mu.Lock()
				childFollowupHasOutput = strings.Contains(out, childProbeToken)
				mu.Unlock()
				item = fixtureAssistant(fixtureChildAnswer)
			}

		case func() bool { mu.Lock(); defer mu.Unlock(); return postChildPhase }() || strings.Contains(latest, "tv-postchild"):
			mu.Lock()
			postChildPhase = true
			rootPostToolReqs++
			rootPayloadSeq = append(rootPayloadSeq, countPayload(body))
			mu.Unlock()
			out := body.output("postchild_probe")
			if out != "" {
				mu.Lock()
				postchildProbeReceived = strings.Contains(out, postchildProbeToken)
				mu.Unlock()
				item = fixtureAssistant("done")
			} else {
				item = codexFixtureCall(body, "postchild_probe", "exec_command", "exec_command",
					map[string]any{"cmd": "echo " + postchildProbeToken, "workdir": workspace})
				if item == nil {
					t.Errorf("postchild phase: no callable tool")
					item = fixtureAssistant("done")
				}
			}

		case strings.Contains(latest, "tv-warmup"):
			item = fixtureAssistant("ready")

		case strings.Contains(latest, "tv-tools"):
			out := body.output("root_probe")
			if out != "" {
				if !strings.Contains(out, rootProbeToken) {
					t.Errorf("root_probe output did not contain the marker token")
				}
				item = fixtureAssistant("tools ready")
			} else {
				item = codexFixtureCall(body, "root_probe", "exec_command", "exec_command",
					map[string]any{"cmd": "echo " + rootProbeToken, "workdir": workspace})
				if item == nil {
					t.Errorf("tools phase: no callable tool")
				}
			}

		case strings.Contains(latest, "tv-spawn"):
			mu.Lock()
			rootPayloadSeq = append(rootPayloadSeq, countPayload(body))
			mu.Unlock()
			switch {
			case body.agentMessage("/root/fixture_child", "/root", fixtureChildAnswer):
				item = fixtureAssistant("child finished, do tv-postchild")
			case body.output(fixtureWaitCall) != "":
				item = fixtureAssistant("child did not finish")
			case body.output(fixtureSpawnCall) != "":
				noteParentSpawnReturned()
				item = body.delegationCall(fixtureWaitCall, "wait_agent", map[string]int{"timeout_ms": 90000})
			default:
				item = body.delegationCall(fixtureSpawnCall, "spawn_agent", map[string]string{"message": "tv-child", "task_name": "fixture_child", "fork_turns": "none"})
			}

		default:
			item = fixtureAssistant("ok")
		}
		if item == nil {
			t.Errorf("no tool among: %s", body.toolNames())
			http.Error(w, "no tool", 400)
			return
		}
		fixtureSSE(w, item)
	}))
	defer model.Close()

	dataProbe := filepath.Join(root, "plugin-data-probe")
	instrumentHooksForProbe(t, pluginDir, dataProbe)
	stripChannelServer(t, pluginDir)

	install := runtime.CodexInstall{Binary: codex, Bun: bun, RoleEntry: roleEntry, Plugin: pluginDir}
	if err := install.Validate(); err != nil {
		t.Fatal(err)
	}
	selection, err := runtime.ResolveCodexModel(model.URL+"/v1", "fixture-model")
	if err != nil {
		t.Fatal(err)
	}
	spec := runtime.SpawnSpec{Generation: 1}
	home, err := runtime.CodexHome(filepath.Join(root, "codex"), spec)
	if err != nil {
		t.Fatal(err)
	}
	boot := write("private/boot-1", "fixture-boot-1\n", 0o600)

	keysDir := filepath.Join(root, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, "projected"), []byte("guard-projected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	legion := legionCopy(t)
	launch := write("launch-bridge", fmt.Sprintf("#!/bin/sh\nexec '%s' \"$@\"\n", strings.ReplaceAll(legion, "'", "'\"'\"'")), 0o700)

	argv := install.Argv(launch, model.URL+"/v1", selection, prompt, gateway)

	worker := exec.CommandContext(ctx, argv[0], argv[1:]...)
	worker.Dir = workspace
	workerPath := os.Getenv("PATH")
	if workerPath == "" {
		workerPath = "/usr/bin:/bin"
	}
	worker.Env = append([]string{
		"HOME=" + root, "PATH=" + workerPath, "TMPDIR=" + filepath.Join(root, "tmp"),
		testMainEnv + "=1", "LEGION_BOOT_TOKEN_FILE=" + boot,
		"LEGION_ROLE=implementer", "LEGION_ISSUE=GUARD-1", "LEGION_GENERATION=1", "LEGION_WORKSPACE=" + workspace,
		"LEGION_DAEMON_URL=" + listener, "AGENT_SECRETS_URL=" + listener,
		"AGENT_SECRETS_MACHINE_IDENTITY=kubernetes", "AGENT_SECRETS_KEY_DIR=" + keysDir,
		"AGENT_SECRETS_MACHINE_TOKEN_FILE=" + filepath.Join(keysDir, "projected"),
		"DISPATCH_TOKEN_BROKER=1", "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
		"ENVOY_URL=" + listener, "ENVOY_NATS_URL=nats://127.0.0.1:1",
		"XDG_RUNTIME_DIR=" + root,
	}, install.Environment(home, prompt, spec)...)

	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}

	rig := startCodexFixtureWorker(t, ctx, worker)
	defer func() { stopCodexFixtureWorker(t, rig) }()

	marker := readNativeBridgeMarker(t, filepath.Join(home, "thread-1.json"))
	sessionID := marker["threadId"]

	roleBinding, _ := json.Marshal(map[string]string{
		"threadId":   sessionID,
		"claimToken": "guard-fixture-" + randomHex(8),
	})
	roleBindingPath := filepath.Join(home, "thread-1.json.role")
	if err := os.WriteFile(roleBindingPath, roleBinding, 0o600); err != nil {
		t.Fatalf("write role binding: %v", err)
	}

	writeDiagScript(t, dataProbe, sessionID, payload)

	rig.start("warmup", "tv-warmup")
	rig.end("warmup", "completed")

	rig.start("tools", "tv-tools generation 1")
	rig.end("tools", "completed")

	var pluginData string
	for tries := 0; tries < 30; tries++ {
		data, err := os.ReadFile(dataProbe)
		if err == nil {
			pluginData = strings.TrimSpace(string(data))
			if pluginData != "" {
				break
			}
			t.Fatal("PostToolUse hook ran but PLUGIN_DATA was empty")
		}
		if !os.IsNotExist(err) {
			t.Fatalf("probe file unreadable: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if pluginData == "" {
		t.Fatal("PostToolUse hook did not write the probe file after tools phase")
	}
	t.Logf("plugin_data_present=%t", pluginData != "")

	inboxDir := filepath.Join(pluginData, "codex-inbox", sessionID)
	waitingDir := filepath.Join(inboxDir, "waiting")
	takenDir := filepath.Join(inboxDir, "taken")
	queuedDir := filepath.Join(inboxDir, "queued")

	go func() {
		defer close(messageInjected)
		select {
		case <-parentSpawnReturned:
		case <-ctx.Done():
			return
		}

		select {
		case <-childToolStarted:
		case <-ctx.Done():
			return
		}

		if err := os.MkdirAll(waitingDir, 0o700); err != nil {
			t.Errorf("mkdir waiting: %v", err)
			return
		}
		item := map[string]string{"content": payload, "eventId": "guard-canary-" + randomHex(4)}
		data, _ := json.Marshal(item)
		mu.Lock()
		canaryName = inboxItemName()
		mu.Unlock()
		tmpFile := filepath.Join(inboxDir, "."+canaryName+".tmp")
		if err := os.WriteFile(tmpFile, data, 0o600); err != nil {
			t.Errorf("write canary tmp: %v", err)
			return
		}
		if err := os.Rename(tmpFile, filepath.Join(waitingDir, canaryName)); err != nil {
			t.Errorf("rename canary: %v", err)
			return
		}
		if err := os.WriteFile(dataProbe+".canary", []byte(canaryName), 0o600); err != nil {
			t.Errorf("write canary name file: %v", err)
		}
		t.Logf("canary injected: bytes=%d", len(data))
	}()

	rig.start("spawn", "tv-spawn")
	rig.end("spawn", "completed")

	rig.start("postchild", "tv-postchild check inbox")
	rig.end("postchild", "completed")

	mu.Lock()
	gotCanaryName := canaryName
	gotHelperSeq := append([]int(nil), helperPayloadSeq...)
	gotRootSeq := append([]int(nil), rootPayloadSeq...)
	gotHelperReqs := helperRequests
	gotRootPostReqs := rootPostToolReqs
	gotChildFollowupOutput := childFollowupHasOutput
	gotPostchildProbe := postchildProbeReceived
	mu.Unlock()

	rootDeliveries, rootReason := validateDelivery(gotRootSeq)
	helperDeliveries, helperReason := validateDelivery(gotHelperSeq)

	if gotCanaryName == "" {
		t.Fatal("canary file was not written to waiting/")
	}

	var takenFiles []string
	for _, e := range readInboxDir(t, takenDir) {
		takenFiles = append(takenFiles, e.Name())
	}
	var queuedFiles []string
	for _, e := range readInboxDir(t, queuedDir) {
		queuedFiles = append(queuedFiles, e.Name())
	}

	canaryTaken := false
	for _, name := range takenFiles {
		if name == gotCanaryName {
			canaryTaken = true
			break
		}
	}
	canaryQueued := false
	for _, name := range queuedFiles {
		if name == gotCanaryName {
			canaryQueued = true
			break
		}
	}

	assertWaitingEmpty(t, waitingDir)
	if canaryTaken && canaryQueued {
		t.Errorf("canary in both taken/ and queued/ (double delivery)")
	}

	t.Logf("helperSeq=%v rootSeq=%v helperReqs=%d rootPostReqs=%d childFollowup=%t postchildProbe=%t canaryTaken=%t canaryQueued=%t takenCount=%d queuedCount=%d",
		gotHelperSeq, gotRootSeq, gotHelperReqs, gotRootPostReqs, gotChildFollowupOutput, gotPostchildProbe, canaryTaken, canaryQueued, len(takenFiles), len(queuedFiles))

	var inboxFileCount int
	_ = filepath.WalkDir(inboxDir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			inboxFileCount++
		}
		return nil
	})
	t.Logf("inboxFileCount=%d", inboxFileCount)

	diag := parseDiag(t, dataProbe)
	t.Logf("diagEntries=%d", len(diag))
	for i, e := range diag {
		t.Logf("diag[%d]: agent_id=%t parent=%t thread=%t:%t canary_out=%t tool=%s exit=%d stderr=%s enc=%t pre=%s:%d:canary=%t:other=%d post=%s:%d:canary=%t:other=%d taken=%t queued=%t plugin=%t",
			i, e.AgentIDNonempty, e.SessionIsParent,
			e.RolloutThreadMatch, e.RolloutThreadValid,
			e.CanaryInOutput, e.ToolName, e.Exit, e.StderrClass,
			e.SidEncodedDiffers,
			e.PreClass, e.PreCount, e.PreCanary, e.PreOther,
			e.PostClass, e.PostCount, e.PostCanary, e.PostOther,
			e.CanaryInTaken, e.CanaryInQueued, e.HasPluginData)
	}

	lastChildBash := -1
	lastParentBash := -1
	for i, e := range diag {
		if e.ToolName != "Bash" {
			continue
		}
		if e.AgentIDNonempty {
			lastChildBash = i
		} else {
			lastParentBash = i
		}
	}
	if lastChildBash < 0 {
		t.Error("no Bash diagnostic from child scope (agent_id_nonempty=true)")
	}
	if lastParentBash < 0 {
		t.Error("no Bash diagnostic from parent scope (agent_id_nonempty=false)")
	}
	if lastParentBash >= 0 && lastChildBash >= 0 && lastParentBash <= lastChildBash {
		t.Errorf("parent Bash at diag[%d] is not after child Bash at diag[%d]; postchild_probe may not have fired", lastParentBash, lastChildBash)
	}

	parentHookEmissions := 0
	helperHookEmissions := 0
	for _, e := range diag {
		if e.CanaryInOutput {
			if e.AgentIDNonempty {
				helperHookEmissions++
			} else {
				parentHookEmissions++
			}
		}
	}
	t.Logf("parentHookEmissions=%d helperHookEmissions=%d", parentHookEmissions, helperHookEmissions)

	if gotHelperReqs < 2 {
		t.Errorf("helperRequests=%d, want >= 2", gotHelperReqs)
	}
	if gotRootPostReqs < 2 {
		t.Errorf("rootPostToolReqs=%d, want >= 2 (tool call + followup)", gotRootPostReqs)
	}
	if !gotChildFollowupOutput {
		t.Error("child tool output did not contain the probe token")
	}
	if !gotPostchildProbe {
		t.Error("postchild tool output did not contain the probe token")
	}

	if expectHelperSees {
		if helperDeliveries != 1 {
			t.Errorf("pre-fix control: helperDeliveries=%d, want 1 (seq=%v reason=%s)", helperDeliveries, gotHelperSeq, helperReason)
		}
		if helperReason != "" {
			t.Errorf("pre-fix control: helper delivery sequence invalid (seq=%v reason=%s)", gotHelperSeq, helperReason)
		}
		if rootDeliveries != 0 {
			t.Errorf("pre-fix control: rootDeliveries=%d, want 0 (seq=%v reason=%s)", rootDeliveries, gotRootSeq, rootReason)
		}
		if helperHookEmissions < 1 {
			t.Errorf("pre-fix control: helperHookEmissions=%d, want >= 1", helperHookEmissions)
		}
		if parentHookEmissions != 0 {
			t.Errorf("pre-fix control: parentHookEmissions=%d, want 0", parentHookEmissions)
		}
		if !canaryTaken {
			t.Error("pre-fix control: canary not in taken/")
		}
		if canaryQueued {
			t.Error("pre-fix control: canary in queued/ (channel server should be stripped)")
		}
	} else {
		if rootDeliveries != 1 {
			t.Errorf("rootDeliveries=%d, want exactly 1 (seq=%v reason=%s)", rootDeliveries, gotRootSeq, rootReason)
		}
		if rootReason != "" {
			t.Errorf("root delivery sequence invalid (seq=%v reason=%s)", gotRootSeq, rootReason)
		}
		if helperDeliveries != 0 {
			t.Errorf("helperDeliveries=%d, want 0 (seq=%v reason=%s)", helperDeliveries, gotHelperSeq, helperReason)
		}
		if helperReason != "" {
			t.Errorf("helper delivery sequence invalid (seq=%v reason=%s)", gotHelperSeq, helperReason)
		}
		if parentHookEmissions != 1 {
			t.Errorf("parentHookEmissions=%d, want exactly 1", parentHookEmissions)
		}
		if helperHookEmissions != 0 {
			t.Errorf("helperHookEmissions=%d, want 0", helperHookEmissions)
		}
		if !canaryTaken {
			if canaryQueued {
				t.Errorf("canary was taken by server (queued/) instead of hook (taken/)")
			} else {
				t.Errorf("canary not in taken/")
			}
		}
		if canaryQueued {
			t.Errorf("canary in queued/ (channel server should be stripped)")
		}
	}
}

func TestGuardRoutingWrongRecipient(t *testing.T) {
	out := t.TempDir()
	currentPlugin := unpackBuiltPlugin(t, locateBuiltTar(t), filepath.Join(out, "current"))
	testGuardRouting(t, createPreFixMutant(t, currentPlugin, out), true)
}

func TestGuardRoutingCurrentHook(t *testing.T) {
	testGuardRouting(t, unpackBuiltPlugin(t, locateBuiltTar(t), filepath.Join(t.TempDir(), "current")), false)
}
