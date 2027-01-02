package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
)

func TestReleaseTellsStartsApartMatchesBunSemver(t *testing.T) {
	cases := map[string]bool{
		"0.155.0": true, "v0.171.0": true, " 0.171.0": true, "=0.171.0": true, "0.171.0+build": true,
		"1.0.0": true, "0.171.0 ": true, "v 0.171.0": true, "=v0.171.0": true, "v=0.171.0": true,
		"  =  0.171.0": true, "00.171.0": true, "0.171.0-": true, "0.171.0+": true, "0.155.0\t": true,
		"\t0.155.0": true, "0.155.0\n": true, "==0.171.0": true, "0.171.0\r": true, "vv0.171.0": true,
		"1.0.0-": true, "18446744073709551615.0.0": true,
		"0.154.9": false, "0.171": false, "0.171.0-alpha.1": false, "0.200.0-0": false, "latest": false,
		"": false, "0.171.0.1": false, "0.171.0x": false, "1": false, "V0.171.0": false,
		"0.171.0-alpha+b": false, "0.155.0 junk": false, "0.171.0 +b": false, "x0.171.0": false,
		"0.155.0||1.0.0": false, "0.171.0\u00a0": false,
	}
	for version, want := range cases {
		if got := releaseTellsStartsApart(version); got != want {
			t.Errorf("releaseTellsStartsApart(%q) = %v; Bun.semver.satisfies(_, \">=0.155.0\") gives %v", version, got, want)
		}
	}
}

func TestStandbyEnvNamesMatchPluginJSON(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), "packages", "claude-envoy", "codex", ".codex-plugin", "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var plugin struct {
		MCPServers struct {
			Envoy struct {
				EnvVars []string `json:"env_vars"`
			} `json:"envoy"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &plugin); err != nil {
		t.Fatal(err)
	}
	if strings.Join(plugin.MCPServers.Envoy.EnvVars, ",") != strings.Join(standbyPluginEnv, ",") {
		t.Errorf("standbyPluginEnv differs from plugin.json mcpServers.envoy.env_vars:\n got %v\nwant %v", standbyPluginEnv, plugin.MCPServers.Envoy.EnvVars)
	}
}

type codexNoProcResult struct {
	stdout, stderr bytes.Buffer
	data           string
}

func runWithoutProc(t *testing.T, name, stdin, psScript string, shift time.Duration, env map[string]string) *codexNoProcResult {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "ps"), []byte("#!/bin/sh\n"+psScript+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := &codexNoProcResult{data: filepath.Join(root, "pd")}
	vars := map[string]string{"PATH": bin + ":/usr/bin:/bin", "HOME": root, "PLUGIN_DATA": out.data}
	for key, value := range env {
		vars[key] = value
	}
	began := time.Now()
	process := &Process{
		Stdin:    strings.NewReader(stdin),
		Stdout:   &out.stdout,
		Stderr:   &out.stderr,
		Lookup:   func(key string) (string, bool) { value, ok := vars[key]; return value, ok },
		Environ:  func() []string { return nil },
		Now:      func() time.Time { return processStart.Add(shift + time.Since(began)) },
		ProcRoot: filepath.Join(root, "no-proc"),
	}
	if code := Execute(context.Background(), process, []string{"hook", name, "--host", "codex"}); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, out.stderr.String())
	}
	return out
}

func TestCodexSessionStartWithoutProcArgumentsUnread(t *testing.T) {
	ps := `case "$2" in lstart=) echo "Sat Nov 21 22:00:00 2026" ;; args=) exec sleep 20 ;; esac`
	shift := hookDeadline(sessionStartHookTimeout) - afterReads - 300*time.Millisecond
	run := runWithoutProc(t, "session-start", `{"cwd":"/w","session_id":"s-args-unread-start","source":"startup","transcript_path":"/t.jsonl"}`, ps, shift, nil)
	pattern := regexp.MustCompile(`envoy: this session was not recorded, because the arguments of codex process \d+ cannot be read \(ps did not answer within \d+ ms\); it gets no Envoy messages`)
	if !pattern.MatchString(run.stderr.String()) {
		t.Errorf("codex-no-proc-hook-args-unread.test.ts:19: stderr %q", run.stderr.String())
	}
	if _, err := os.Stat(filepath.Join(run.data, "codex-sessions")); err == nil {
		entries, _ := os.ReadDir(filepath.Join(run.data, "codex-sessions"))
		if len(entries) > 0 {
			t.Errorf("a record was written: %v", entries)
		}
	}
}

func TestCodexSessionStartWithoutProcStartUnread(t *testing.T) {
	ps := `case "$2" in lstart=) exec sleep 20 ;; esac`
	shift := hookDeadline(sessionStartHookTimeout) - afterReads - 300*time.Millisecond
	run := runWithoutProc(t, "session-start", `{"cwd":"/w","session_id":"s-budget","source":"startup","transcript_path":"/t.jsonl"}`, ps, shift, nil)
	waited := regexp.MustCompile(`\((ps did not answer within (\d+) ms|no time was left to run ps)\)`).FindStringSubmatch(run.stderr.String())
	if waited == nil || !strings.Contains(run.stderr.String(), "this session was not recorded") {
		t.Fatalf("codex-no-proc-hook-ps-hangs.test.ts:23: stderr %q", run.stderr.String())
	}
	if waited[2] != "" {
		if ms, _ := strconv.Atoi(waited[2]); ms > 12500 {
			t.Errorf("ps was given %d ms, past 12500", ms)
		}
	}
}

func TestCodexSessionEndWithoutProcStartUnread(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "pd")
	session := "s-end-unread-start"
	pid := os.Getppid()
	file, err := sharedCodexRecordFile(data, pid, session)
	if err != nil {
		t.Fatal(err)
	}
	started, generation, source := "ps:Sat Nov 21 22:00:00 2026", "load-1", "startup"
	if err := writeCodexSessionRecord(file, &codexSessionRecord{SessionID: session, TranscriptPath: "/rollout.jsonl", CodexHome: filepath.Join(data, "home", ".codex"), Cwd: root, Source: &source, Generation: &generation, CodexStarted: &started}); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{"PATH": "/nonexistent-bin", "HOME": root, "PLUGIN_DATA": data}
	var stdout, stderr bytes.Buffer
	process := &Process{
		Stdin:    strings.NewReader(`{"session_id":"s-end-unread-start"}`),
		Stdout:   &stdout,
		Stderr:   &stderr,
		Lookup:   func(key string) (string, bool) { value, ok := vars[key]; return value, ok },
		Environ:  func() []string { return nil },
		Getppid:  func() int { return pid },
		ProcRoot: filepath.Join(root, "no-proc"),
	}
	if code := Execute(context.Background(), process, []string{"hook", "session-end", "--host", "codex"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stderr.String(), "envoy: the end of session s-end-unread-start was not marked, because the start of codex process ") {
		t.Errorf("codex-no-proc.test.ts:259: stderr %q", stderr.String())
	}
	if _, err := os.Stat(sharedCodexEndedFile(file, generation)); err == nil {
		t.Error("the thread was marked ended")
	}
}

func TestStandbyWithoutPluginRoot(t *testing.T) {
	root := t.TempDir()
	vars := map[string]string{"PATH": os.Getenv("PATH")}
	run := &Invocation{Process: &Process{Lookup: func(key string) (string, bool) { value, ok := vars[key]; return value, ok }}}
	err := run.spawnCodexEnvoyStandby(filepath.Join(root, "pd"), 1, "1", codexStandbyLogFile(filepath.Join(root, "servers")))
	if err == nil || !strings.HasPrefix(err.Error(), "PLUGIN_ROOT is unset") {
		t.Fatalf("spawn without PLUGIN_ROOT: %v", err)
	}
	if info, statErr := os.Stat(codexStandbyLogFile(filepath.Join(root, "servers"))); statErr != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the standby log is opened first, as codex-standby.ts:157 does: %v", statErr)
	}
}
