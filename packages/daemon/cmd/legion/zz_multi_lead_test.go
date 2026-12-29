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
)

const channelServerProofFile = "channel-server-proof"
const sessionStartProofFile = "session-start-proof"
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
		`try{require("fs").writeFileSync("` + jsDir + `/` + channelEntryPrefix + `"+_type,` +
		`_pid+"\n"+!!_pd+"\n"+_cat+"\n"+_type+"\n"+"` + jsNonce + `")}catch(_){}`
	if err := os.WriteFile(entrypoint, prependMarker(original, marker), 0o700); err != nil {
		t.Fatalf("write instrumented envoy-channel.js: %v", err)
	}
}

func instrumentSessionStartMarker(t *testing.T, pluginDir string) {
	t.Helper()
	entrypoint := filepath.Join(pluginDir, "dist", "codex-hook.js")
	original, err := os.ReadFile(entrypoint)
	if err != nil {
		t.Fatalf("read codex-hook.js: %v", err)
	}
	if len(original) == 0 {
		t.Fatal("codex-hook.js is empty")
	}
	marker := `if(process.argv.includes("session-start")){try{require("fs").writeFileSync(` +
		`(process.env.PLUGIN_DATA||"/dev/null")+"/` + sessionStartProofFile +
		`",String(process.pid))}catch{}}`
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
		instrumentSessionStartMarker(t, pluginDir)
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

		var pluginData string
		for tries := 0; tries < 30; tries++ {
			data, err := os.ReadFile(dataProbe)
			if err == nil {
				pluginData = strings.TrimSpace(string(data))
				if pluginData != "" {
					break
				}
				t.Fatal("PostToolUse ran but PLUGIN_DATA was empty")
			}
			if !os.IsNotExist(err) {
				t.Fatalf("probe: %v", err)
			}
			time.Sleep(200 * time.Millisecond)
		}
		if pluginData == "" {
			t.Fatal("PostToolUse did not write probe file")
		}
		sl := diagChannelServerEvidence(t, name, pluginData, home)

		sessionStartProof := filepath.Join(pluginData, sessionStartProofFile)
		hookStarted := false
		for tries := 0; tries < 20; tries++ {
			if info, err := os.Stat(sessionStartProof); err == nil && info.Size() > 0 {
				hookStarted = true
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !hookStarted {
			t.Errorf("%s: missing proof: session-start hook (proof=%s)", name, fileProbe(sessionStartProof))
		}

		channelServerStarted := false
		entryFiles, _ := filepath.Glob(filepath.Join(proofDir, channelEntryPrefix+"*"))
		var validEntry *channelEntry
		for _, ef := range entryFiles {
			e, st := parseChannelEntry(ef)
			t.Logf("%s: channel-entry file=%s parse=%s type=%s pid=%d pd=%t cat=%s nonce=%s",
				name, filepath.Base(ef), st, e.ptype, e.pid, e.pd, e.cat, e.nonce)
			if st != "ok" {
				t.Errorf("%s: channel entry invalid (%s): %s", name, st, filepath.Base(ef))
				continue
			}
			if e.nonce != channelNonce {
				t.Errorf("%s: channel entry nonce mismatch: got %s want %s", name, e.nonce, channelNonce)
				continue
			}
			validEntry = &e
		}
		if validEntry == nil {
			t.Errorf("%s: no valid channel entry with correct nonce in %s", name, proofDir)
		} else {
			t.Logf("%s: accepted channel entry type=%s pid=%d pd=%t cat=%s",
				name, validEntry.ptype, validEntry.pid, validEntry.pd, validEntry.cat)
		}

		controlDir := filepath.Join(root, "channel-controls")
		if err := os.MkdirAll(controlDir, 0o700); err != nil {
			t.Fatal(err)
		}
		controlNonce := randomHex(8)
		hookOnlyEntries, _ := filepath.Glob(filepath.Join(controlDir, channelEntryPrefix+"*"))
		if len(hookOnlyEntries) > 0 {
			t.Error("control/hook-only: empty control dir has channel entries")
		}
		corruptFile := filepath.Join(controlDir, channelEntryPrefix+"standby-hook")
		if err := os.WriteFile(corruptFile, []byte(""), 0o600); err == nil {
			_, cst := parseChannelEntry(corruptFile)
			if cst == "ok" {
				t.Error("control/corrupt: empty entry accepted")
			}
			os.Remove(corruptFile)
		}
		swapFile := filepath.Join(controlDir, channelEntryPrefix+"standby-hook")
		if err := os.WriteFile(swapFile, []byte("123\ntrue\nok\nstandby-hook\nwrong-nonce-abc"), 0o600); err == nil {
			se, sst := parseChannelEntry(swapFile)
			if sst == "ok" && se.nonce == controlNonce {
				t.Error("control/swapped: wrong nonce accepted as matching")
			}
			os.Remove(swapFile)
		}
		otherFile := filepath.Join(controlDir, channelEntryPrefix+"other")
		if err := os.WriteFile(otherFile, []byte("123\ntrue\nnone\nother\n"+controlNonce), 0o600); err == nil {
			_, ost := parseChannelEntry(otherFile)
			if ost == "ok" {
				t.Error("control/wrong-startup: type=other accepted")
			}
			os.Remove(otherFile)
		}

		inboxDir := filepath.Join(pluginData, "codex-inbox", sessionID)
		waitingDir := filepath.Join(inboxDir, "waiting")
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
		if entries, err := os.ReadDir(takenDir); err == nil {
			for _, e := range entries {
				if e.Name() == gotCanaryName {
					canaryTaken = true
				}
			}
		}
		if entries, err := os.ReadDir(queuedDir); err == nil {
			for _, e := range entries {
				if e.Name() == gotCanaryName {
					canaryQueued = true
				}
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

		if validEntry != nil && rootDeliveries == 1 && (canaryTaken || canaryQueued) {
			channelServerStarted = true
		}
		if validEntry != nil && !channelServerStarted {
			t.Errorf("%s: channel launched (type=%s pid=%d) but delivery exchange not observed (rootDel=%d taken=%t queued=%t class=%s)",
				name, validEntry.ptype, validEntry.pid, rootDeliveries, canaryTaken, canaryQueued, sl.class)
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
