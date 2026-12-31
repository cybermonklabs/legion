//go:build codex_guard_routing

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const channelServerProofFile = "channel-server-proof"
const sessionStartProofFile = "session-start-proof"
const startupInboxProbeFile = "startup-probe.json"
const channelSentinelToken = "CHMK:"
const channelEntryPrefix = "channel-entry-"

func prependMarker(original []byte, marker string) []byte {
	var patched []byte
	if strings.HasPrefix(string(original), "#!") {
		nl := strings.IndexByte(string(original), '\n')
		if nl < 0 || nl >= len(original)-1 {
			patched = append(patched, original...)
			patched = append(patched, '\n')
			patched = append(patched, marker+"\n"...)
		} else {
			patched = append(patched, original[:nl+1]...)
			patched = append(patched, marker+"\n"...)
			patched = append(patched, original[nl+1:]...)
		}
	} else {
		patched = append([]byte(marker+"\n"), original...)
	}
	return patched
}

func jsQuotePath(p string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`)
	return r.Replace(p)
}

type channelEntry struct {
	pid   int
	pd    bool
	cat   string
	ptype string
	nonce string
}

var validChannelTypes = map[string]bool{
	"standby-hook": true,
	"standby":      true,
	"owner":        true,
}

var validChannelCats = map[string]bool{
	"none": true, "ok": true, "missing-data": true,
	"ENOENT": true, "EACCES": true,
	"ReferenceError": true, "TypeError": true, "other": true,
}

func parseChannelEntry(path string) (channelEntry, string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return channelEntry{}, "unreadable"
	}
	if len(data) == 0 {
		return channelEntry{}, "empty"
	}
	lines := strings.SplitN(string(data), "\n", 6)
	if len(lines) < 5 {
		return channelEntry{}, "truncated"
	}
	pid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil || pid <= 0 {
		return channelEntry{}, "bad-pid"
	}
	pd := strings.TrimSpace(lines[1])
	if pd != "true" && pd != "false" {
		return channelEntry{}, "bad-pd"
	}
	cat := strings.TrimSpace(lines[2])
	if !validChannelCats[cat] {
		return channelEntry{}, "bad-cat"
	}
	ptype := strings.TrimSpace(lines[3])
	if !validChannelTypes[ptype] {
		return channelEntry{}, "bad-type"
	}
	nonce := strings.TrimSpace(lines[4])
	if nonce == "" {
		return channelEntry{}, "no-nonce"
	}
	return channelEntry{pid: pid, pd: pd == "true", cat: cat, ptype: ptype, nonce: nonce}, "ok"
}

type channelCheckResult struct {
	owner   *channelEntry
	standby *channelEntry
	errors  []string
}

func checkChannelEntries(proofDir, nonce string) channelCheckResult {
	var r channelCheckResult
	entryFiles, _ := filepath.Glob(filepath.Join(proofDir, channelEntryPrefix+"*"))
	for _, ef := range entryFiles {
		if strings.HasSuffix(ef, ".tmp") {
			continue
		}
		e, st := parseChannelEntry(ef)
		if st != "ok" {
			r.errors = append(r.errors, fmt.Sprintf("invalid entry (%s): %s", st, filepath.Base(ef)))
			continue
		}
		if e.nonce != nonce {
			r.errors = append(r.errors, fmt.Sprintf("nonce mismatch: got %s want %s in %s", e.nonce, nonce, filepath.Base(ef)))
			continue
		}
		switch e.ptype {
		case "owner":
			if r.owner != nil {
				r.errors = append(r.errors, "duplicate owner entry")
			}
			r.owner = &e
		case "standby-hook", "standby":
			if r.standby != nil {
				r.errors = append(r.errors, "duplicate standby entry")
			}
			r.standby = &e
		default:
			r.errors = append(r.errors, fmt.Sprintf("unexpected type %s", e.ptype))
		}
	}
	return r
}

func instrumentChannelEntrypoint(t *testing.T, pluginDir, proofDir, nonce string) {
	t.Helper()
	if err := os.MkdirAll(proofDir, 0o700); err != nil {
		t.Fatalf("create channel proof dir: %v", err)
	}
	entrypoint := filepath.Join(pluginDir, "dist", "envoy-channel.js")
	original, err := os.ReadFile(entrypoint)
	if err != nil {
		t.Fatalf("read envoy-channel.js: %v", err)
	}
	if len(original) == 0 {
		t.Fatal("envoy-channel.js is empty")
	}
	jsDir := jsQuotePath(proofDir)
	jsNonce := jsQuotePath(nonce)
	marker := `var _pd=process.env.PLUGIN_DATA,_a=process.argv;` +
		`var _type="other";` +
		`if(_a.includes("--codex-standby")){_type=_a.includes("--from-hook")?"standby-hook":"standby"}` +
		`else if(_a.includes("--host")&&_a[_a.indexOf("--host")+1]==="codex"){_type="owner"}` +
		`var _cat="none",_pid=process.pid;` +
		`if(_type.startsWith("standby")){` +
		`if(_pd){try{require("fs").writeFileSync(_pd+"/` +
		channelServerProofFile + `",String(_pid));_cat="ok"}` +
		`catch(_e){var _c=_e&&_e.code,_n=_e&&_e.constructor&&_e.constructor.name;` +
		`_cat=_c==="ENOENT"?"ENOENT":_c==="EACCES"?"EACCES":` +
		`_n==="ReferenceError"?"ReferenceError":_n==="TypeError"?"TypeError":"other"}}` +
		`else{_cat="missing-data"}` +
		`process.stderr.write("` + channelSentinelToken +
		`pd="+!!_pd+" w="+_cat+"\n")}` +
		`var _f="` + jsDir + `/` + channelEntryPrefix + `"+_type,_t=_f+"."+_pid+".tmp";` +
		`try{require("fs").writeFileSync(_t,` +
		`_pid+"\n"+!!_pd+"\n"+_cat+"\n"+_type+"\n"+"` + jsNonce + `");` +
		`require("fs").renameSync(_t,_f)}catch(_){}`
	if err := os.WriteFile(entrypoint, prependMarker(original, marker), 0o700); err != nil {
		t.Fatalf("write instrumented envoy-channel.js: %v", err)
	}
}

func instrumentSessionStartMarker(t *testing.T, pluginDir string, holdStartupCleanup bool) {
	t.Helper()
	entrypoint := filepath.Join(pluginDir, "dist", "codex-hook.js")
	original, err := os.ReadFile(entrypoint)
	if err != nil {
		t.Fatalf("read codex-hook.js: %v", err)
	}
	if len(original) == 0 {
		t.Fatal("codex-hook.js is empty")
	}
	// SessionStart publishes the record that starts the channel runtime. Seed an
	// entry with no content before publication so only startup cleanup can remove it.
	marker := fmt.Sprintf(`if (process.argv.includes("session-start")) {
  const input = await Bun.stdin.text();
  Bun.stdin.text = async () => input;
  const fs = require("node:fs");
  const { join } = require("node:path");
  const thread = encodeURIComponent(JSON.parse(input).session_id);
  const data = process.env.PLUGIN_DATA;
  const waiting = join(data, "codex-inbox", thread, "waiting");
  fs.mkdirSync(waiting, { recursive: true, mode: 0o700 });
  fs.writeFileSync(join(waiting, %q), "{}", { mode: 0o600 });
  if (%t) fs.writeFileSync(join(waiting, "..", "fixture-hold-startup-cleanup"), "");
  fs.writeFileSync(join(data, %q + "-" + thread), String(process.pid));
}`, startupInboxProbeFile, holdStartupCleanup, sessionStartProofFile)
	if err := os.WriteFile(entrypoint, prependMarker(original, marker), 0o700); err != nil {
		t.Fatalf("write instrumented codex-hook.js: %v", err)
	}
}

func verifyChannelHookInstalled(t *testing.T, pluginDir string) {
	t.Helper()
	hooksPath := filepath.Join(pluginDir, "hooks", "hooks.json")
	hooksData, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatalf("read hooks.json: %v", err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(hooksData, &doc); err != nil {
		t.Fatalf("parse hooks.json: %v", err)
	}
	found := false
	for _, group := range doc.Hooks["SessionStart"] {
		for _, hook := range group.Hooks {
			if strings.Contains(hook.Command, "codex-hook.js") &&
				strings.Contains(hook.Command, "session-start") {
				found = true
				break
			}
		}
		if found {
			break
		}
	}
	if !found {
		t.Fatal("hooks.json has no SessionStart codex-hook.js session-start command (channel server not installed)")
	}
}

func fileProbe(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "missing"
		}
		return "unreadable"
	}
	if info.Size() == 0 {
		return "empty"
	}
	return fmt.Sprintf("%d", info.Size())
}

func dirCount(path string) (dirs, files int, state string) {
	entries, err := os.ReadDir(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, "missing"
		}
		return 0, 0, "unreadable"
	}
	for _, e := range entries {
		if e.IsDir() {
			dirs++
		} else {
			files++
		}
	}
	return dirs, files, "present"
}

func marketplaceProbe(codexHome string) (channelBytes int, channelMarker bool, hookBytes int, hookMarker bool, state string) {
	entries, err := os.ReadDir(codexHome)
	if err != nil {
		return 0, false, 0, false, "home-unreadable"
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "marketplace.") {
			continue
		}
		distDir := filepath.Join(codexHome, e.Name(), "plugins", "codex-envoy", "dist")
		ch, err := os.ReadFile(filepath.Join(distDir, "envoy-channel.js"))
		if err != nil {
			return 0, false, 0, false, "channel-missing"
		}
		hk, err := os.ReadFile(filepath.Join(distDir, "codex-hook.js"))
		if err != nil {
			return len(ch), strings.Contains(string(ch[:min(len(ch), 300)]), channelServerProofFile),
				0, false, "hook-missing"
		}
		return len(ch),
			strings.Contains(string(ch[:min(len(ch), 300)]), channelServerProofFile),
			len(hk),
			strings.Contains(string(hk[:min(len(hk), 300)]), sessionStartProofFile),
			"present"
	}
	return 0, false, 0, false, "no-marketplace"
}

type standbyLogResult struct {
	lines    int
	class    string
	sentinel bool
	pdSet    string
	writeCat string
}

func classifyStandbyLog(path string) standbyLogResult {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return standbyLogResult{class: "missing"}
		}
		return standbyLogResult{class: "unreadable"}
	}
	if len(data) == 0 {
		return standbyLogResult{class: "empty"}
	}
	text := string(data)
	r := standbyLogResult{lines: strings.Count(text, "\n")}
	for _, line := range strings.Split(text, "\n") {
		if after, ok := strings.CutPrefix(line, channelSentinelToken); ok {
			r.sentinel = true
			for _, field := range strings.Fields(after) {
				k, v, _ := strings.Cut(field, "=")
				switch k {
				case "pd":
					switch v {
					case "true", "false":
						r.pdSet = v
					default:
						r.pdSet = "invalid"
					}
				case "w":
					switch v {
					case "ok", "missing-data", "ENOENT", "EACCES", "ReferenceError", "TypeError", "other":
						r.writeCat = v
					default:
						r.writeCat = "invalid"
					}
				}
			}
			break
		}
	}
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "cannot find module") || strings.Contains(lower, "module not found"):
		r.class = "module-not-found"
	case strings.Contains(lower, "enoent"):
		r.class = "enoent"
	case strings.Contains(lower, "eacces") || strings.Contains(lower, "permission denied"):
		r.class = "eacces"
	case strings.Contains(lower, "syntaxerror") || strings.Contains(lower, "syntax error"):
		r.class = "syntax-error"
	case strings.Contains(lower, "referenceerror"):
		r.class = "reference-error"
	case strings.Contains(lower, "typeerror"):
		r.class = "type-error"
	case strings.Contains(lower, "channel server failed"):
		r.class = "has-error"
	case strings.Contains(text, "envoy-channel:"):
		r.class = "operational"
	case r.sentinel && r.lines <= 2:
		r.class = "sentinel-only"
	default:
		r.class = "unclassified"
	}
	return r
}

func proofSearchUnderServers(pluginData string) (found bool, location string) {
	serversDir := filepath.Join(pluginData, "codex-servers")
	entries, err := os.ReadDir(serversDir)
	if err != nil {
		return false, "servers-unreadable"
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		candidate := filepath.Join(serversDir, e.Name(), channelServerProofFile)
		if info, err := os.Stat(candidate); err == nil && info.Size() > 0 {
			return true, "in-servers-subdir"
		}
	}
	return false, "not-in-servers"
}

func diagChannelServerEvidence(t *testing.T, name, pluginData, codexHome string) standbyLogResult {
	t.Helper()
	sessDirs, sessFiles, sessState := dirCount(filepath.Join(pluginData, "codex-sessions"))
	srvDirs, srvFiles, srvState := dirCount(filepath.Join(pluginData, "codex-servers"))
	standbyState := "not-applicable"
	var sl standbyLogResult
	if srvState == "present" && srvDirs > 0 {
		entries, _ := os.ReadDir(filepath.Join(pluginData, "codex-servers"))
		for _, e := range entries {
			if e.IsDir() {
				logPath := filepath.Join(pluginData, "codex-servers", e.Name(), "standby.log")
				standbyState = fileProbe(logPath)
				sl = classifyStandbyLog(logPath)
				break
			}
		}
	}
	pluginDirs, pluginFiles, pluginState := dirCount(pluginData)
	chBytes, chMarker, hkBytes, hkMarker, mktState := marketplaceProbe(codexHome)
	proofFound, proofLocation := proofSearchUnderServers(pluginData)
	t.Logf("%s: diag sessions=%s(%dd%df) servers=%s(%dd%df) standby=%s(lines=%d,class=%s,sentinel=%t,pd=%s,w=%s) pluginData=%s(%dd%df) market=%s(ch=%d,chM=%t,hk=%d,hkM=%t) proofSearch=%t(%s)",
		name,
		sessState, sessDirs, sessFiles,
		srvState, srvDirs, srvFiles,
		standbyState, sl.lines, sl.class, sl.sentinel, sl.pdSet, sl.writeCat,
		pluginState, pluginDirs, pluginFiles,
		mktState, chBytes, chMarker, hkBytes, hkMarker,
		proofFound, proofLocation)
	return sl
}

func TestMultiLeadDelivery(t *testing.T) {
	tarPath := locateBuiltTar(t)
	codex, bun := codexFixturePrograms(t)
	listener := startGuardListener(t)

	payloadAlpha := "multi-lead-alpha-" + randomHex(6)
	payloadBeta := "multi-lead-beta-" + randomHex(6)

	var overlapArrived atomic.Int32
	overlapGate := make(chan struct{})
	var overlapProved atomic.Bool

	var injectedCount atomic.Int32
	allInjected := make(chan struct{})

	type leadResult struct {
		rootDeliveries     int
		helperDeliveries   int
		crossRoot          int
		crossHelper        int
		canaryTaken        bool
		canaryQueued       bool
		sessionID          string
		sessionStartProof  bool
		channelServerProof bool
	}
	var results [2]leadResult
	var resultMu sync.Mutex

	runLead := func(t *testing.T, idx int, name, myPayload, otherPayload string) {
		t.Helper()
		root, write := codexFixtureRoot(t)
		workspace := filepath.Join(root, "repo")
		write("repo/README.md", "fixture\n", 0o600)

		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		defer cancel()

		pluginDir := unpackBuiltPlugin(t, tarPath, filepath.Join(root, "plugin-tar"))

		verifyChannelHookInstalled(t, pluginDir)
		instrumentSessionStartMarker(t, pluginDir, name == "beta")
		proofDir := filepath.Join(root, "channel-proof")
		channelNonce := randomHex(8)
		instrumentChannelEntrypoint(t, pluginDir, proofDir, channelNonce)

		dataProbe := filepath.Join(root, "plugin-data-probe")
		instrumentHooksForProbe(t, pluginDir, dataProbe)

		roleEntry := write("role.js", guardRoleFixture, 0o644)
		gateway := write("gateway/token", "fixture-gateway\n", 0o600)
		prompt := write("instructions.md", "Use the scripted fixture tools.\n", 0o600)

		var mu sync.Mutex
		messageInjected := make(chan struct{})
		postChildPhase := false
		var helperSeq, rootSeq []int
		helperReqs := 0
		rootPostReqs := 0
		childFollowupOK := false
		postchildProbeOK := false
		crossHelper := 0
		crossRoot := 0

		countOf := func(body fixtureModelRequest, payload string) int {
			n := 0
			for _, input := range body.Input {
				n += strings.Count(string(input.Content), payload)
			}
			return n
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
				helperReqs++
				reqNum := helperReqs
				helperSeq = append(helperSeq, countOf(body, myPayload))
				crossHelper += countOf(body, otherPayload)
				mu.Unlock()

				if reqNum == 1 {
					if overlapArrived.Add(1) == 2 {
						overlapProved.Store(true)
						close(overlapGate)
					}
					select {
					case <-overlapGate:
					case <-ctx.Done():
						t.Errorf("%s: overlap gate timed out", name)
						http.Error(w, "timeout", 500)
						return
					}
					select {
					case <-allInjected:
					case <-ctx.Done():
						t.Errorf("%s: allInjected gate timed out", name)
						http.Error(w, "timeout", 500)
						return
					}
					item = codexFixtureCall(body, "child_send", "exec_command", "exec_command",
						map[string]any{"cmd": "echo " + childProbeToken, "workdir": workspace})
					if item == nil {
						t.Errorf("%s: child: no callable tool", name)
						item = fixtureAssistant(fixtureChildAnswer)
					}
				} else {
					out := body.output("child_send")
					mu.Lock()
					childFollowupOK = strings.Contains(out, childProbeToken)
					mu.Unlock()
					item = fixtureAssistant(fixtureChildAnswer)
				}

			case func() bool { mu.Lock(); defer mu.Unlock(); return postChildPhase }() || strings.Contains(latest, "tv-postchild"):
				mu.Lock()
				postChildPhase = true
				rootPostReqs++
				rootSeq = append(rootSeq, countOf(body, myPayload))
				crossRoot += countOf(body, otherPayload)
				mu.Unlock()

				out := body.output("postchild_probe")
				if out != "" {
					mu.Lock()
					postchildProbeOK = strings.Contains(out, postchildProbeToken)
					mu.Unlock()
					item = fixtureAssistant("done")
				} else {
					item = codexFixtureCall(body, "postchild_probe", "exec_command", "exec_command",
						map[string]any{"cmd": "echo " + postchildProbeToken, "workdir": workspace})
					if item == nil {
						t.Errorf("%s: postchild: no callable tool", name)
						item = fixtureAssistant("done")
					}
				}

			case strings.Contains(latest, "tv-spawn"):
				mu.Lock()
				rootSeq = append(rootSeq, countOf(body, myPayload))
				crossRoot += countOf(body, otherPayload)
				mu.Unlock()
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

			case strings.Contains(latest, "tv-warmup"):
				item = fixtureAssistant("ready")

			case strings.Contains(latest, "tv-tools"):
				out := body.output("root_probe")
				if out != "" {
					item = fixtureAssistant("tools ready")
				} else {
					item = codexFixtureCall(body, "root_probe", "exec_command", "exec_command",
						map[string]any{"cmd": "echo " + rootProbeToken, "workdir": workspace})
					if item == nil {
						t.Errorf("%s: tools: no callable tool", name)
					}
				}

			default:
				item = fixtureAssistant("ok")
			}
			if item == nil {
				t.Errorf("%s: no tool among: %s", name, body.toolNames())
				http.Error(w, "no tool", 400)
				return
			}
			fixtureSSE(w, item)
		}))
		defer model.Close()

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
		launch := write("launch-bridge", fmt.Sprintf("#!/bin/sh\nexec '%s' \"$@\"\n", strings.ReplaceAll(legion, "'", `'"'"'`)), 0o700)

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
			"LEGION_ROLE=implementer", "LEGION_ISSUE=" + strings.ToUpper(name) + "-1",
			"LEGION_GENERATION=1", "LEGION_WORKSPACE=" + workspace,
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
		if sessionID == "" {
			t.Fatalf("%s: bridge marker threadId is empty", name)
		}
		t.Logf("%s: sessionID=%s", name, sessionID)

		roleBinding, _ := json.Marshal(map[string]string{
			"threadId":   sessionID,
			"claimToken": "guard-fixture-" + randomHex(8),
		})
		if err := os.WriteFile(filepath.Join(home, "thread-1.json.role"), roleBinding, 0o600); err != nil {
			t.Fatalf("write role binding: %v", err)
		}

		writeDiagScript(t, dataProbe, sessionID, myPayload)

		rig.start("warmup", "tv-warmup")
		rig.end("warmup", "completed")

		rig.start("tools", "tv-tools generation 1")
		rig.end("tools", "completed")

		pluginData := testwait.Until(t, name+" PostToolUse to write plugin-data probe", func() (string, bool) {
			data, err := os.ReadFile(dataProbe)
			if err != nil {
				if !os.IsNotExist(err) {
					t.Fatalf("probe: %v", err)
				}
				return "", false
			}
			pd := strings.TrimSpace(string(data))
			if pd == "" {
				t.Fatal("PostToolUse ran but PLUGIN_DATA was empty")
			}
			return pd, true
		})
		sl := diagChannelServerEvidence(t, name, pluginData, home)

		inboxDir := filepath.Join(pluginData, "codex-inbox", sessionID)
		waitingDir := filepath.Join(inboxDir, "waiting")
		sessionStartProof := filepath.Join(pluginData, sessionStartProofFile+"-"+sessionID)
		testwait.Eventually(t, name+" session-start hook to write proof", func() bool {
			info, err := os.Stat(sessionStartProof)
			return err == nil && info.Size() > 0
		})
		hookStarted := true

		channelServerStarted := false
		chk := testwait.Until(t, name+" channel entries for owner and standby-hook", func() (channelCheckResult, bool) {
			r := checkChannelEntries(proofDir, channelNonce)
			return r, r.owner != nil && r.standby != nil
		})
		for _, e := range chk.errors {
			t.Errorf("%s: channel entry: %s", name, e)
		}
		if chk.owner != nil {
			t.Logf("%s: channel owner type=%s pid=%d pd=%t cat=%s nonce=%s",
				name, chk.owner.ptype, chk.owner.pid, chk.owner.pd, chk.owner.cat, chk.owner.nonce)
		}
		if chk.standby != nil {
			t.Logf("%s: channel standby type=%s pid=%d pd=%t cat=%s nonce=%s",
				name, chk.standby.ptype, chk.standby.pid, chk.standby.pd, chk.standby.cat, chk.standby.nonce)
			if chk.standby.ptype == "standby" && !chk.standby.pd {
				t.Logf("%s: standby lacks PLUGIN_DATA (expected for detached bun standby)", name)
			}
		}
		if chk.owner != nil && chk.standby != nil && chk.owner.pid == chk.standby.pid {
			t.Errorf("%s: owner and standby have the same pid=%d (must be distinct processes)", name, chk.owner.pid)
		}

		controlNonce := randomHex(8)

		emptyDir := filepath.Join(root, "ctrl-empty")
		if err := os.MkdirAll(emptyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if ec := checkChannelEntries(emptyDir, controlNonce); ec.owner != nil || ec.standby != nil {
			t.Error("control/empty: empty dir matched owner or standby")
		}

		corruptDir := filepath.Join(root, "ctrl-corrupt")
		if err := os.MkdirAll(corruptDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(corruptDir, channelEntryPrefix+"standby-hook"), []byte(""), 0o600); err != nil {
			t.Fatal(err)
		}
		if cr := checkChannelEntries(corruptDir, controlNonce); cr.standby != nil {
			t.Error("control/corrupt: empty entry accepted as standby")
		} else if len(cr.errors) == 0 {
			t.Error("control/corrupt: no error reported for empty entry")
		}

		nonceDir := filepath.Join(root, "ctrl-nonce")
		if err := os.MkdirAll(nonceDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nonceDir, channelEntryPrefix+"standby-hook"), []byte("123\ntrue\nok\nstandby-hook\nwrong-nonce-abc"), 0o600); err != nil {
			t.Fatal(err)
		}
		if nr := checkChannelEntries(nonceDir, controlNonce); nr.standby != nil {
			t.Error("control/nonce: wrong-nonce entry accepted as standby")
		}

		typeDir := filepath.Join(root, "ctrl-type")
		if err := os.MkdirAll(typeDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(typeDir, channelEntryPrefix+"other"), []byte("123\ntrue\nnone\nother\n"+controlNonce), 0o600); err != nil {
			t.Fatal(err)
		}
		if tr := checkChannelEntries(typeDir, controlNonce); tr.owner != nil || tr.standby != nil {
			t.Error("control/wrong-type: type=other accepted as owner or standby")
		}

		missingOwnerDir := filepath.Join(root, "ctrl-no-owner")
		if err := os.MkdirAll(missingOwnerDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(missingOwnerDir, channelEntryPrefix+"standby-hook"), []byte("123\ntrue\nok\nstandby-hook\n"+controlNonce), 0o600); err != nil {
			t.Fatal(err)
		}
		if mor := checkChannelEntries(missingOwnerDir, controlNonce); mor.standby == nil {
			t.Error("control/missing-owner: valid standby-hook entry rejected")
		} else if mor.owner != nil {
			t.Error("control/missing-owner: owner found where none written")
		}

		missingStandbyDir := filepath.Join(root, "ctrl-no-standby")
		if err := os.MkdirAll(missingStandbyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(missingStandbyDir, channelEntryPrefix+"owner"), []byte("456\nfalse\nnone\nowner\n"+controlNonce), 0o600); err != nil {
			t.Fatal(err)
		}
		if msr := checkChannelEntries(missingStandbyDir, controlNonce); msr.owner == nil {
			t.Error("control/missing-standby: valid owner entry rejected")
		} else if msr.standby != nil {
			t.Error("control/missing-standby: standby found where none written")
		}

		startupProbe := filepath.Join(waitingDir, startupInboxProbeFile)
		deadline, _ := ctx.Deadline()
		if name != "beta" {
			testwait.WithinPolling(t, time.Until(deadline), testwait.Poll, name+" channel startup to discard the inbox probe", func() bool {
				_, err := os.Stat(startupProbe)
				if err != nil && !os.IsNotExist(err) {
					t.Fatalf("%s: check inbox startup probe: %v", name, err)
				}
				return os.IsNotExist(err)
			})
		}

		takenDir := filepath.Join(inboxDir, "taken")
		queuedDir := filepath.Join(inboxDir, "queued")

		var canaryName string
		go func(inboxDir, waitingDir, dataProbe string) {
			select {
			case <-overlapGate:
			case <-ctx.Done():
				close(messageInjected)
				return
			}
			if err := os.MkdirAll(waitingDir, 0o700); err != nil {
				t.Errorf("%s: mkdir waiting: %v", name, err)
				if injectedCount.Add(1) == 2 {
					close(allInjected)
				}
				close(messageInjected)
				return
			}
			item := map[string]string{"content": myPayload, "eventId": name + "-canary-" + randomHex(4)}
			data, _ := json.Marshal(item)
			mu.Lock()
			canaryName = inboxItemName()
			mu.Unlock()
			tmpFile := filepath.Join(inboxDir, "."+canaryName+".tmp")
			if err := os.WriteFile(tmpFile, data, 0o600); err != nil {
				t.Errorf("%s: write canary: %v", name, err)
				if injectedCount.Add(1) == 2 {
					close(allInjected)
				}
				close(messageInjected)
				return
			}
			if err := os.Rename(tmpFile, filepath.Join(waitingDir, canaryName)); err != nil {
				t.Errorf("%s: rename canary: %v", name, err)
				if injectedCount.Add(1) == 2 {
					close(allInjected)
				}
				close(messageInjected)
				return
			}
			if err := os.WriteFile(dataProbe+".canary", []byte(canaryName), 0o600); err != nil {
				t.Errorf("%s: write canary name: %v", name, err)
			}
			t.Logf("%s: canary injected: bytes=%d", name, len(data))
			if name == "beta" {
				release := filepath.Join(inboxDir, "fixture-canary-published")
				if err := os.WriteFile(release+".tmp", []byte(canaryName), 0o600); err != nil {
					t.Errorf("%s: write startup cleanup release: %v", name, err)
				} else if err := os.Rename(release+".tmp", release); err != nil {
					t.Errorf("%s: release startup cleanup: %v", name, err)
				}
				cleanupReceipt := filepath.Join(inboxDir, "fixture-cleanup-receipt")
				if !testwait.Holds(time.Until(deadline), testwait.Poll, func() bool {
					_, err := os.Stat(cleanupReceipt)
					return err == nil
				}) {
					t.Errorf("%s: startup cleanup did not finish after injection", name)
				} else {
					data, err := os.ReadFile(cleanupReceipt)
					if err != nil || string(data) != canaryName {
						t.Errorf("%s: startup cleanup did not remove the canary: %q (%v)", name, data, err)
					} else {
						t.Logf("%s: startup cleanup removed the canary after injection", name)
					}
				}
			}

			if injectedCount.Add(1) == 2 {
				close(allInjected)
			}
			close(messageInjected)
		}(inboxDir, waitingDir, dataProbe)

		rig.start("spawn", "tv-spawn")
		rig.end("spawn", "completed")

		rig.start("postchild", "tv-postchild check inbox")
		rig.end("postchild", "completed")

		mu.Lock()
		gotCanaryName := canaryName
		gotHelperSeq := append([]int(nil), helperSeq...)
		gotRootSeq := append([]int(nil), rootSeq...)
		gotHelperReqs := helperReqs
		gotRootPostReqs := rootPostReqs
		gotChildFollowup := childFollowupOK
		gotPostchildProbe := postchildProbeOK
		gotCrossHelper := crossHelper
		gotCrossRoot := crossRoot
		mu.Unlock()

		rootDeliveries, rootReason := validateDelivery(gotRootSeq)
		helperDeliveries, helperReason := validateDelivery(gotHelperSeq)

		canaryTaken, canaryQueued := false, false
		for _, e := range readInboxDir(t, takenDir) {
			if e.Name() == gotCanaryName {
				canaryTaken = true
			}
		}
		for _, e := range readInboxDir(t, queuedDir) {
			if e.Name() == gotCanaryName {
				canaryQueued = true
			}
		}

		t.Logf("%s: rootSeq=%v helperSeq=%v rootDel=%d helperDel=%d taken=%t queued=%t helperReqs=%d rootPostReqs=%d childFollowup=%t postchildProbe=%t crossRoot=%d crossHelper=%d",
			name, gotRootSeq, gotHelperSeq, rootDeliveries, helperDeliveries,
			canaryTaken, canaryQueued, gotHelperReqs, gotRootPostReqs,
			gotChildFollowup, gotPostchildProbe, gotCrossRoot, gotCrossHelper)

		if rootDeliveries != 1 {
			t.Errorf("%s: rootDeliveries=%d, want 1 (seq=%v reason=%s)", name, rootDeliveries, gotRootSeq, rootReason)
		}
		if rootReason != "" {
			t.Errorf("%s: root delivery invalid (seq=%v reason=%s)", name, gotRootSeq, rootReason)
		}
		if helperDeliveries != 0 {
			t.Errorf("%s: helperDeliveries=%d, want 0 (seq=%v reason=%s)", name, helperDeliveries, gotHelperSeq, helperReason)
		}
		if !canaryTaken && !canaryQueued {
			t.Errorf("%s: canary not in taken/ or queued/ (silent loss)", name)
		}
		if canaryTaken && canaryQueued {
			t.Errorf("%s: canary in both taken/ and queued/ (double delivery)", name)
		}
		assertWaitingEmpty(t, waitingDir)
		if gotCrossRoot > 0 {
			t.Errorf("%s: other lead's payload appeared in root input %d times", name, gotCrossRoot)
		}
		if gotCrossHelper > 0 {
			t.Errorf("%s: other lead's payload appeared in helper input %d times", name, gotCrossHelper)
		}
		if gotHelperReqs < 2 {
			t.Errorf("%s: helperRequests=%d, want >= 2", name, gotHelperReqs)
		}
		if gotRootPostReqs < 2 {
			t.Errorf("%s: rootPostToolReqs=%d, want >= 2", name, gotRootPostReqs)
		}
		if !gotChildFollowup {
			t.Errorf("%s: child tool output did not contain probe token", name)
		}
		if !gotPostchildProbe {
			t.Errorf("%s: postchild tool output did not contain probe token", name)
		}

		if chk.owner != nil && chk.standby != nil && rootDeliveries == 1 && (canaryTaken || canaryQueued) {
			channelServerStarted = true
		}
		if chk.owner != nil && chk.standby != nil && !channelServerStarted {
			t.Errorf("%s: channel launched (owner pid=%d, standby pid=%d) but delivery exchange not observed (rootDel=%d taken=%t queued=%t class=%s)",
				name, chk.owner.pid, chk.standby.pid, rootDeliveries, canaryTaken, canaryQueued, sl.class)
		}

		resultMu.Lock()
		results[idx] = leadResult{
			rootDeliveries:     rootDeliveries,
			helperDeliveries:   helperDeliveries,
			crossRoot:          gotCrossRoot,
			crossHelper:        gotCrossHelper,
			canaryTaken:        canaryTaken,
			canaryQueued:       canaryQueued,
			sessionID:          sessionID,
			sessionStartProof:  hookStarted,
			channelServerProof: channelServerStarted,
		}
		resultMu.Unlock()
	}

	t.Run("overlap", func(t *testing.T) {
		t.Run("alpha", func(t *testing.T) {
			t.Parallel()
			runLead(t, 0, "alpha", payloadAlpha, payloadBeta)
		})
		t.Run("beta", func(t *testing.T) {
			t.Parallel()
			runLead(t, 1, "beta", payloadBeta, payloadAlpha)
		})
	})

	if !overlapProved.Load() {
		t.Error("no actual overlap between leads")
	}

	resultMu.Lock()
	alphaID := results[0].sessionID
	betaID := results[1].sessionID
	resultMu.Unlock()
	if alphaID == "" {
		t.Error("alpha sessionID is empty")
	}
	if betaID == "" {
		t.Error("beta sessionID is empty")
	}
	if alphaID == betaID {
		t.Errorf("alpha and beta have the same sessionID=%s (expected distinct)", alphaID)
	}
	t.Logf("sessionIDs: alpha=%s beta=%s distinct=%t", alphaID, betaID, alphaID != betaID)

	if !results[0].sessionStartProof {
		t.Error("alpha: missing proof: session-start hook")
	}
	if !results[1].sessionStartProof {
		t.Error("beta: missing proof: session-start hook")
	}
	if !results[0].channelServerProof {
		t.Error("alpha: missing proof: channel server")
	}
	if !results[1].channelServerProof {
		t.Error("beta: missing proof: channel server")
	}

	t.Logf("alpha: rootDel=%d helperDel=%d crossRoot=%d crossHelper=%d taken=%t queued=%t hookProof=%t channelProof=%t",
		results[0].rootDeliveries, results[0].helperDeliveries,
		results[0].crossRoot, results[0].crossHelper,
		results[0].canaryTaken, results[0].canaryQueued, results[0].sessionStartProof, results[0].channelServerProof)
	t.Logf("beta: rootDel=%d helperDel=%d crossRoot=%d crossHelper=%d taken=%t queued=%t hookProof=%t channelProof=%t",
		results[1].rootDeliveries, results[1].helperDeliveries,
		results[1].crossRoot, results[1].crossHelper,
		results[1].canaryTaken, results[1].canaryQueued, results[1].sessionStartProof, results[1].channelServerProof)
}
