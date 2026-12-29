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

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
	`(?m)^\s*if\s*\(\s*"agent_id"\s+in\s+input\s*&&\s*typeof\s+input\.agent_id\s*===?\s*"string"\s*&&\s*input\.agent_id\s*!==?\s*""\s*\)\s*\n?\s*return;?\s*$`,
)

var transcriptPathGuardRE = regexp.MustCompile(
	`(?ms)if\s*\(\s*!\s*\(\s*"transcript_path"\s*in\s+input\s*\)\s*\|\|\s*rolloutThreadId\s*\(\s*input\.transcript_path\s*\)\s*!==?\s*sessionId\.toLowerCase\s*\(\s*\)\s*\)\s*return;?`,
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

// instrumentHooksForProbe wraps the PostToolUse hook command in hooks.json.
// The wrapper captures PLUGIN_DATA to probePath, runs the real hook with its
// original stdin/stdout/exit, and appends one JSON-parsed diagnostics line
// per invocation to probePath+".diag". The diagnostic script at
// probePath+".diag.js" must be written (see writeDiagScript) before the
// first PostToolUse fires.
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
	// Shell wrapper: save PLUGIN_DATA, capture stdin, check inbox state
	// before the hook runs, run the real hook, check inbox state after,
	// and pass all data to the diagnostic extractor.
	instrumentedCmd := strings.Join([]string{
		`printf '%s' "$PLUGIN_DATA" > ` + qp + ` 2>/dev/null`,
		`_in=` + qp + `.in.$$`,
		`_out=` + qp + `.out.$$`,
		`_err=` + qp + `.err.$$`,
		`_pre=` + qp + `.pre.$$`,
		`cat > "$_in"`,
		// Extract session_id from stdin JSON for inbox path construction.
		// The hook uses encodeURIComponent(session_id) but for UUID values
		// this is a no-op. We check both the raw and URI-safe path.
		`_sid=$(sed -n 's/.*"session_id"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$_in" | head -1)`,
		// Pre-hook inbox check: classify the waiting directory state.
		`_wdir="$PLUGIN_DATA/codex-inbox/$_sid/waiting"`,
		`if [ -z "$PLUGIN_DATA" ]; then printf "pre_class=no_plugin_data pre_count=0\n" > "$_pre"`,
		`elif [ -z "$_sid" ]; then printf "pre_class=no_session_id pre_count=0\n" > "$_pre"`,
		`elif [ ! -e "$_wdir" ]; then printf "pre_class=enoent pre_count=0\n" > "$_pre"`,
		`elif [ ! -d "$_wdir" ]; then printf "pre_class=not_dir pre_count=0\n" > "$_pre"`,
		`elif [ ! -r "$_wdir" ]; then printf "pre_class=eacces pre_count=0\n" > "$_pre"`,
		`else _c=0; for _f in "$_wdir"/*.json; do [ -f "$_f" ] && _c=$((_c+1)); done; printf "pre_class=ok pre_count=%d\n" "$_c" > "$_pre"; fi`,
		// Run the real hook.
		originalCmd + ` < "$_in" > "$_out" 2>"$_err"`,
		`_rc=$?`,
		// Post-hook inbox check: append to the pre file.
		`if [ -d "$_wdir" ] && [ -r "$_wdir" ]; then _c=0; for _f in "$_wdir"/*.json; do [ -f "$_f" ] && _c=$((_c+1)); done; printf "post_class=ok post_count=%d\n" "$_c" >> "$_pre"`,
		`elif [ ! -e "$_wdir" ]; then printf "post_class=enoent post_count=0\n" >> "$_pre"`,
		`else printf "post_class=other post_count=0\n" >> "$_pre"; fi`,
		// Replay hook output.
		`cat "$_out"`,
		`cat "$_err" >&2`,
		// Run diagnostic extractor.
		`bun ` + qs + ` "$_in" "$_out" "$_err" "$_pre" "$_rc" >> ` + qd + ` 2>/dev/null`,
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

// writeDiagScript creates the diagnostic extractor script that the hook
// wrapper calls after each invocation. It parses the hook's stdin JSON,
// stdout, stderr and the shell wrapper's pre/post inbox check file. The
// pre-check runs before the hook and the post-check runs after, so a
// change in waiting count reveals whether the hook took the file. It
// replicates the rolloutThreadId logic from codex-tool-hook.ts. It also
// classifies stderr into known error categories instead of hiding errors.
func writeDiagScript(t *testing.T, probePath, sessionID, canary string) {
	t.Helper()
	sid, _ := json.Marshal(sessionID)
	can, _ := json.Marshal(canary)
	script := fmt.Sprintf(`const { basename, join } = require("path");
const fs = require("fs");
const inp = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
const out = fs.readFileSync(process.argv[3], "utf8");
let hookStderr = "";
try { hookStderr = fs.readFileSync(process.argv[4], "utf8"); } catch {}
// Parse the shell wrapper's pre/post inbox check file.
let preClass = "missing", preCount = 0, postClass = "missing", postCount = 0;
try {
  const lines = fs.readFileSync(process.argv[5], "utf8").trim().split("\n");
  for (const line of lines) {
    const m1 = line.match(/^pre_class=(\S+)\s+pre_count=(\d+)/);
    if (m1) { preClass = m1[1]; preCount = parseInt(m1[2], 10); }
    const m2 = line.match(/^post_class=(\S+)\s+post_count=(\d+)/);
    if (m2) { postClass = m2[1]; postCount = parseInt(m2[2], 10); }
  }
} catch {}
const rc = parseInt(process.argv[6], 10);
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
const parentSID = %s;
const canaryStr = %s;
const threadFromPath = rolloutThreadId(inp.transcript_path);
const hookSid = typeof inp.session_id === "string" ? inp.session_id : "";
// Classify stderr into known categories.
let stderrClass = "none";
if (hookStderr.length > 0) {
  if (hookStderr.includes("no current parent role receipt")) stderrClass = "no_role_receipt";
  else if (hookStderr.includes("ENOENT")) stderrClass = "enoent";
  else if (hookStderr.includes("EACCES")) stderrClass = "eacces";
  else if (hookStderr.toLowerCase().includes("error")) stderrClass = "other_error";
  else stderrClass = "info";
}
const d = {
  agent_id_nonempty: typeof inp.agent_id === "string" && inp.agent_id !== "",
  session_is_parent: hookSid === parentSID,
  rollout_thread_matches: threadFromPath === parentSID.toLowerCase(),
  rollout_thread_valid: threadFromPath !== undefined,
  canary_in_output: out.includes(canaryStr),
  tool_name: typeof inp.tool_name === "string" ? inp.tool_name : "",
  exit: rc,
  stderr_class: stderrClass,
  sid_encoded_differs: encodeURIComponent(hookSid) !== hookSid,
  pre_class: preClass,
  pre_count: preCount,
  post_class: postClass,
  post_count: postCount,
  canary_visible_pre: preClass === "ok" && preCount > 0,
  has_plugin_data: (process.env.PLUGIN_DATA || process.env.CLAUDE_PLUGIN_DATA || "").length > 0,
};
process.stdout.write(JSON.stringify(d) + "\n");
`, string(sid), string(can))
	if err := os.WriteFile(probePath+".diag.js", []byte(script), 0o600); err != nil {
		t.Fatalf("write diag script: %v", err)
	}
}

// diagEntry represents one JSON line from the diagnostic extractor script.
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
	PostClass          string `json:"post_class"`
	PostCount          int    `json:"post_count"`
	CanaryVisiblePre   bool   `json:"canary_visible_pre"`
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

// createPreFixMutant removes both the agent_id guard and the transcript_path
// guard, reproducing the hook behavior before the fix in 2c98ca0db. With both
// guards removed, a child agent's PostToolUse can process the root's inbox
// when the inbox path matches, delivering the canary to the wrong recipient.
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
	mutantData = transcriptPathGuardRE.ReplaceAll(mutantData, []byte("/* TRANSCRIPT_PATH GUARD REMOVED */"))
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

	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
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
	messageInjected := make(chan struct{})
	postChildPhase := false
	helperPayloadCount := 0
	rootPayloadCount := 0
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
			helperPayloadCount += countPayload(body)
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
			rootPayloadCount += countPayload(body)
			mu.Unlock()
			// A tool call in the postchild turn triggers PostToolUse after the
			// canary has been injected. Without this, the hook never runs on a
			// root turn that follows the injection.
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
			switch {
			case body.agentMessage("/root/fixture_child", "/root", fixtureChildAnswer):
				item = fixtureAssistant("child finished, do tv-postchild")
			case body.output(fixtureWaitCall) != "":
				item = fixtureAssistant("child did not finish")
			case body.output(fixtureSpawnCall) != "":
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

	// Instrument the plugin's hooks.json with an absolute probe path so
	// that the PostToolUse hook records PLUGIN_DATA without depending on
	// any forwarded environment variable.
	dataProbe := filepath.Join(root, "plugin-data-probe")
	instrumentHooksForProbe(t, pluginDir, dataProbe)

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

	// Write the diagnostic extractor script now that session_id is known.
	// This must exist before the first PostToolUse fires (tools phase).
	writeDiagScript(t, dataProbe, sessionID, payload)

	// A warm-up turn lets the Codex CLI finish starting MCP servers and
	// discovering tools. Without this, the first model request may arrive
	// before Code Mode or plugin tools are registered.
	rig.start("warmup", "tv-warmup")
	rig.end("warmup", "completed")

	rig.start("tools", "tv-tools generation 1")
	rig.end("tools", "completed")

	// The instrumented PostToolUse hook writes PLUGIN_DATA to the probe file.
	// The hook runs synchronously after each tool call, so the probe file
	// appears once the first tool phase ends.
	var pluginData string
	for tries := 0; tries < 30; tries++ {
		data, err := os.ReadFile(dataProbe)
		if err == nil {
			pluginData = strings.TrimSpace(string(data))
			if pluginData != "" {
				break
			}
			// File exists but is empty; PLUGIN_DATA was not set.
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

	go func() {
		select {
		case <-childToolStarted:
		case <-ctx.Done():
			close(messageInjected)
			return
		}

		if err := os.MkdirAll(waitingDir, 0o700); err != nil {
			t.Errorf("mkdir waiting: %v", err)
			close(messageInjected)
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
			close(messageInjected)
			return
		}
		if err := os.Rename(tmpFile, filepath.Join(waitingDir, canaryName)); err != nil {
			t.Errorf("rename canary: %v", err)
			close(messageInjected)
			return
		}
		t.Logf("canary injected: bytes=%d", len(data))
		close(messageInjected)
	}()

	rig.start("spawn", "tv-spawn")
	rig.end("spawn", "completed")

	rig.start("postchild", "tv-postchild check inbox")
	rig.end("postchild", "completed")

	mu.Lock()
	gotCanaryName := canaryName
	gotHelperPayload := helperPayloadCount
	gotRootPayload := rootPayloadCount
	gotHelperReqs := helperRequests
	gotRootPostReqs := rootPostToolReqs
	gotChildFollowupOutput := childFollowupHasOutput
	gotPostchildProbe := postchildProbeReceived
	mu.Unlock()

	if gotCanaryName == "" {
		t.Fatal("canary file was not written to waiting/")
	}

	var takenFiles []string
	if entries, err := os.ReadDir(takenDir); err == nil {
		for _, e := range entries {
			takenFiles = append(takenFiles, e.Name())
		}
	}

	canaryTaken := false
	for _, name := range takenFiles {
		if name == gotCanaryName {
			canaryTaken = true
			break
		}
	}

	t.Logf("helperPayload=%d rootPayload=%d helperReqs=%d rootPostReqs=%d childFollowup=%t postchildProbe=%t canaryTaken=%t takenCount=%d",
		gotHelperPayload, gotRootPayload, gotHelperReqs, gotRootPostReqs, gotChildFollowupOutput, gotPostchildProbe, canaryTaken, len(takenFiles))

	// Count inbox files without logging paths.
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

	// Parse structured diagnostics from hook invocations.
	diag := parseDiag(t, dataProbe)
	t.Logf("diagEntries=%d", len(diag))
	for i, e := range diag {
		t.Logf("diag[%d]: agent_id=%t parent=%t thread_match=%t thread_valid=%t canary_out=%t tool=%s exit=%d stderr=%s sid_enc=%t pre=%s:%d post=%s:%d plugin=%t",
			i, e.AgentIDNonempty, e.SessionIsParent, e.RolloutThreadMatch, e.RolloutThreadValid,
			e.CanaryInOutput, e.ToolName, e.Exit,
			e.StderrClass, e.SidEncodedDiffers,
			e.PreClass, e.PreCount, e.PostClass, e.PostCount, e.HasPluginData)
	}

	// Assert both child and parent Bash probes ran in their expected scopes.
	// Child Bash: agent_id_nonempty=true (child agent). Parent Bash without
	// agent_id: the root's tool probes (root_probe and postchild_probe).
	var childBash, parentBash int
	for _, e := range diag {
		if e.ToolName != "Bash" {
			continue
		}
		if e.AgentIDNonempty {
			childBash++
		} else {
			parentBash++
		}
	}
	if childBash == 0 {
		t.Error("no Bash diagnostic from child scope (agent_id_nonempty=true)")
	}
	if parentBash == 0 {
		t.Error("no Bash diagnostic from parent scope (agent_id_nonempty=false)")
	}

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
		// Pre-fix control: both guards removed (agent_id and transcript_path).
		// Without the guards, the child's PostToolUse can process the root's
		// inbox and deliver the canary to the helper's model request.
		if gotHelperPayload == 0 {
			t.Error("pre-fix control: helper did not see canary (expected wrong delivery)")
		}
		if !canaryTaken {
			t.Error("pre-fix control: canary file was not moved to taken/")
		}
	} else {
		// Current hook: both guards present. Only the root's PostToolUse
		// processes the inbox. The canary appears in the root's model request.
		if gotRootPayload != 1 {
			t.Errorf("rootPayloadCount=%d, want exactly 1", gotRootPayload)
		}
		if gotHelperPayload != 0 {
			t.Errorf("helperPayloadCount=%d, want 0 (helper should not see canary)", gotHelperPayload)
		}
		if !canaryTaken {
			t.Errorf("canary file was not moved to taken/")
		}
	}
}

func TestGuardRouting(t *testing.T) {
	tarPath := locateBuiltTar(t)

	out := t.TempDir()
	currentPlugin := unpackBuiltPlugin(t, tarPath, filepath.Join(out, "current"))
	preFixPlugin := createPreFixMutant(t, currentPlugin, out)

	t.Run("WrongRecipient", func(t *testing.T) {
		testGuardRouting(t, preFixPlugin, true)
	})
	t.Run("CurrentHook", func(t *testing.T) {
		testGuardRouting(t, currentPlugin, false)
	})
}
