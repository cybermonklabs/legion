package codexacp

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	rootThread  = "01a16d62-8b29-72ab-88b3-77a7bc9478d2"
	otherThread = "01a16d62-8b29-72ab-88b3-77a7bc9478d3"
	rolloutPath = "sessions/2026/12/26/rollout-2026-12-26T06-00-00-" + rootThread + ".jsonl"
	rolloutHead = `{"timestamp":"2026-12-26T06:00:00.000Z","type":"session_meta","payload":{"id":"` + rootThread + `","cli_version":"0.171.0","source":"vscode"}}`
)

type request struct {
	ID     int            `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

type codexFixture struct {
	home, marketplace string
	cfg               Config
	starts            int
	requests          []request
	configAtStart     string
	hookTrust         string
	openedID          string
	openedPath        string
	lastDir           string
	refuse            string
}

func newCodexFixture(t *testing.T) *codexFixture {
	t.Helper()
	claimHome := t.TempDir()
	home := filepath.Join(claimHome, "7")
	f := &codexFixture{
		home:        home,
		marketplace: filepath.Join(home, "marketplace.x", ".agents", "plugins", "marketplace.json"),
		openedID:    rootThread,
		openedPath:  filepath.Join(home, rolloutPath),
	}
	dir := filepath.Join(claimHome, `check out "7"`)
	for _, made := range []string{filepath.Dir(f.marketplace), dir} {
		if err := os.MkdirAll(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture(t, f.marketplace, `{"name":"legion","plugins":[{"name":"codex-envoy","source":{"source":"local","path":"./plugins/codex-envoy"}}]}`)
	writeFixture(t, filepath.Join(home, "config.toml"), "model = \"gpt-5.5\"\n[features]\ngoals = false\n")
	f.cfg = Config{
		Codex:       "/opt/legion/codex/bin/codex",
		Dir:         dir,
		Env:         []string{"CODEX_HOME=" + home, "LEGION_CODEX_FRESH_GENERATION=7"},
		ThreadFile:  filepath.Join(home, "thread-7.json"),
		Marketplace: f.marketplace,
		Title:       "Legion tester · WIDGETS-7",
		start:       f.start,
	}
	return f
}

func writeFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *codexFixture) start(context.Context) (io.ReadWriteCloser, error) {
	f.starts++
	config, err := os.ReadFile(filepath.Join(f.home, "config.toml"))
	if err != nil {
		return nil, err
	}
	f.configAtStart = string(config)
	client, server := net.Pipe()
	if err := errors.Join(client.SetDeadline(time.Now().Add(10*time.Second)), server.SetDeadline(time.Now().Add(10*time.Second))); err != nil {
		return nil, err
	}
	go f.serve(server)
	return client, nil
}

func (f *codexFixture) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	lines, answers := bufio.NewScanner(conn), json.NewEncoder(conn)
	for lines.Scan() {
		var r request
		if json.Unmarshal(lines.Bytes(), &r) != nil {
			return
		}
		f.requests = append(f.requests, r)
		if r.ID == 0 {
			continue
		}
		if r.Method == f.refuse {
			_ = answers.Encode(map[string]any{"id": r.ID, "error": map[string]any{"code": -32600, "message": "refused"}})
			continue
		}
		_ = answers.Encode(map[string]any{"method": "thread/status/changed", "params": map[string]any{}})
		_ = answers.Encode(map[string]any{"id": r.ID, "result": f.answer(r)})
	}
}

func (f *codexFixture) answer(r request) any {
	switch r.Method {
	case "thread/read":
		return map[string]any{"thread": map[string]string{"id": rootThread, "cwd": cmp.Or(f.lastDir, f.cfg.Dir)}}
	case "thread/start":
		return map[string]any{"thread": map[string]string{"id": f.openedID, "path": f.openedPath}}
	case "thread/name/set":
		_ = os.MkdirAll(filepath.Dir(f.openedPath), 0o700)
		_ = os.WriteFile(f.openedPath, []byte(rolloutHead+"\n"), 0o600)
	case "config/batchWrite":
		if f.hookTrust == "" {
			f.hookTrust = "trusted"
		}
	case "hooks/list":
		var hooks []map[string]any
		status := "untrusted"
		if f.hookTrust != "" {
			status = f.hookTrust
		}
		for _, event := range []string{"sessionStart", "sessionEnd", "postToolUse", "stop"} {
			hooks = append(hooks, map[string]any{
				"key": "codex-envoy@legion:hooks/hooks.json:" + event, "currentHash": "sha256:" + event,
				"pluginId": "codex-envoy@legion", "eventName": event, "enabled": true, "trustStatus": status,
			})
		}
		return map[string]any{"data": []any{map[string]any{"hooks": hooks}}}
	}
	return map[string]any{}
}

func (f *codexFixture) methods() []string {
	var methods []string
	for _, r := range f.requests {
		methods = append(methods, r.Method)
	}
	return methods
}

func (f *codexFixture) params(t *testing.T, method string) map[string]any {
	t.Helper()
	for _, r := range f.requests {
		if r.Method == method {
			return r.Params
		}
	}
	t.Fatalf("Codex got no %s among %v", method, f.methods())
	return nil
}

func (f *codexFixture) prepare(t *testing.T) (*Prepared, error) {
	t.Helper()
	prepared, err := Prepare(t.Context(), f.cfg)
	if prepared != nil {
		t.Cleanup(func() { _ = prepared.Close() })
	}
	return prepared, err
}

func (f *codexFixture) marker(t *testing.T, name string) threadMarker {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.home, name))
	if err != nil {
		t.Fatal(err)
	}
	var marker threadMarker
	if err := json.Unmarshal(data, &marker); err != nil {
		t.Fatal(err)
	}
	return marker
}

func TestPrepareOpensAThreadThatThePreviousReleaseCanResume(t *testing.T) {
	t.Parallel()
	f := newCodexFixture(t)
	prepared, err := f.prepare(t)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.ThreadID != rootThread {
		t.Fatalf("prepared thread %q, want %q", prepared.ThreadID, rootThread)
	}
	want := threadMarker{ThreadID: rootThread, TranscriptPath: f.openedPath}
	if got := f.marker(t, "thread-7.json"); got != want {
		t.Fatalf("the resume marker = %+v, want %+v", got, want)
	}
	if got := f.params(t, "thread/start")["cwd"]; got != f.cfg.Dir {
		t.Errorf("the thread started in %v, want %s", got, f.cfg.Dir)
	}
	if got := f.params(t, "thread/name/set"); got["threadId"] != rootThread || got["name"] != f.cfg.Title {
		t.Errorf("the thread's name request = %v", got)
	}
}

func TestPrepareStartsNoWorkerProcessAndNoHookInTheShortRun(t *testing.T) {
	t.Parallel()
	f := newCodexFixture(t)
	if _, err := f.prepare(t); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"initialize", "initialized", "thread/start", "thread/name/set",
		"plugin/install", "hooks/list", "config/batchWrite", "hooks/list",
	}
	if got := f.methods(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Codex got %v, want the thread opened before the plugin is installed: %v", got, want)
	}
	if got := f.params(t, "thread/start")["config"]; !reflect.DeepEqual(got, map[string]any{"mcp_servers.legion.enabled": false}) {
		t.Errorf("the short run's thread keeps the role server: config %v", got)
	}
	if _, reloads := f.params(t, "config/batchWrite")["reloadUserConfig"]; reloads {
		t.Error("the trust write reloads the open thread, which then runs the plugin's SessionEnd hook")
	}
}

func TestPrepareTrustsEachHookOfThePlugin(t *testing.T) {
	t.Parallel()
	f := newCodexFixture(t)
	if _, err := f.prepare(t); err != nil {
		t.Fatal(err)
	}
	edits, _ := f.params(t, "config/batchWrite")["edits"].([]any)
	got := map[string]any{}
	for _, edit := range edits {
		row, _ := edit.(map[string]any)
		got[row["keyPath"].(string)] = row["value"]
	}
	want := map[string]any{}
	for _, event := range []string{"sessionStart", "sessionEnd", "postToolUse", "stop"} {
		want[`hooks.state."codex-envoy@legion:hooks/hooks.json:`+event+`".trusted_hash`] = "sha256:" + event
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("trusted hooks = %v, want %v", got, want)
	}

	refused := newCodexFixture(t)
	refused.hookTrust = "modified"
	if _, err := refused.prepare(t); err == nil {
		t.Fatal("a plugin whose hooks Codex does not trust passed preparation")
	}
}

func TestPrepareLeavesTheCheckoutsOwnSettingsOut(t *testing.T) {
	t.Parallel()
	f := newCodexFixture(t)
	if _, err := f.prepare(t); err != nil {
		t.Fatal(err)
	}
	quoted, err := json.Marshal(f.cfg.Dir)
	if err != nil {
		t.Fatal(err)
	}
	want := "\n[projects." + string(quoted) + "]\ntrust_level = \"untrusted\"\n"
	if !strings.HasSuffix(f.configAtStart, want) || !strings.HasPrefix(f.configAtStart, "model = \"gpt-5.5\"\n") {
		t.Fatalf("config.toml when Codex started = %q, want its settings and then %q", f.configAtStart, want)
	}
}

func TestPrepareResumesTheRecordedThreadAndOpensNone(t *testing.T) {
	t.Parallel()
	f := newCodexFixture(t)
	first, err := f.prepare(t)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	f.requests, f.hookTrust = nil, ""
	f.cfg.ThreadFile = filepath.Join(f.home, "thread-8.json")
	f.cfg.ResumeMarker = filepath.Join(f.home, "thread-7.json")
	f.cfg.ResumeThreadID, f.cfg.ResumeTranscript = rootThread, f.openedPath
	again, err := f.prepare(t)
	if err != nil {
		t.Fatal(err)
	}
	if again.ThreadID != rootThread || f.marker(t, "thread-8.json") != f.marker(t, "thread-7.json") {
		t.Fatalf("the resumed launch is bound to %q, marker %+v", again.ThreadID, f.marker(t, "thread-8.json"))
	}
	for _, method := range f.methods() {
		if strings.HasPrefix(method, "thread/") && method != "thread/read" {
			t.Errorf("a resume sent %s", method)
		}
	}
	if f.params(t, "plugin/install")["marketplacePath"] != f.marketplace {
		t.Error("a resume did not install the launch's plugin")
	}
}

func TestPrepareNeverOpensANewThreadInPlaceOfAResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *codexFixture)
	}{
		{"the transcript is gone", func(t *testing.T, f *codexFixture) {
			if err := os.Remove(f.openedPath); err != nil {
				t.Fatal(err)
			}
		}},
		{"the transcript is empty", func(t *testing.T, f *codexFixture) { writeFixture(t, f.openedPath, "") }},
		{"the marker is gone", func(t *testing.T, f *codexFixture) {
			if err := os.Remove(f.cfg.ResumeMarker); err != nil {
				t.Fatal(err)
			}
		}},
		{"another thread is asked for", func(_ *testing.T, f *codexFixture) { f.cfg.ResumeThreadID = otherThread }},
		{"only the ID is given", func(_ *testing.T, f *codexFixture) { f.cfg.ResumeMarker, f.cfg.ResumeTranscript = "", "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCodexFixture(t)
			first, err := f.prepare(t)
			if err != nil {
				t.Fatal(err)
			}
			if err := first.Close(); err != nil {
				t.Fatal(err)
			}
			f.starts = 0
			f.cfg.ThreadFile = filepath.Join(f.home, "thread-8.json")
			f.cfg.ResumeMarker = filepath.Join(f.home, "thread-7.json")
			f.cfg.ResumeThreadID, f.cfg.ResumeTranscript = rootThread, f.openedPath
			tc.change(t, f)
			if _, err := f.prepare(t); err == nil {
				t.Fatal("preparation passed without the recorded thread")
			}
			if f.starts != 0 {
				t.Errorf("Codex was started %d times for a thread that cannot be resumed", f.starts)
			}
			if _, err := os.Lstat(f.cfg.ThreadFile); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a failed resume left a marker: %v", err)
			}
		})
	}
}

func TestPrepareRefusesAThreadThatItCannotRecord(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*codexFixture){
		"a transcript outside the home": func(f *codexFixture) {
			f.openedPath = filepath.Join(filepath.Dir(f.home), "rollout-"+rootThread+".jsonl")
		},
		"an ID that is no thread ID": func(f *codexFixture) { f.openedID = "latest" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newCodexFixture(t)
			change(f)
			if _, err := f.prepare(t); err == nil {
				t.Fatal("the thread was accepted")
			}
			if _, err := os.Lstat(f.cfg.ThreadFile); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the refused thread left a marker: %v", err)
			}
		})
	}
}

func TestPrepareNamesTheCallThatCodexRefused(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"initialize", "thread/start", "thread/name/set", "plugin/install", "hooks/list", "config/batchWrite"} {
		f := newCodexFixture(t)
		f.refuse = method
		if _, err := f.prepare(t); err == nil || !strings.Contains(err.Error(), method) || !strings.Contains(err.Error(), "-32600") {
			t.Errorf("Codex refused %s, and preparation answered %v", method, err)
		}
	}
}

func TestPrepareHoldsTheClaimUntilItIsClosed(t *testing.T) {
	t.Parallel()
	f := newCodexFixture(t)
	first, err := f.prepare(t)
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.ThreadFile = filepath.Join(f.home, "thread-8.json")
	if _, err := f.prepare(t); err == nil || !strings.Contains(err.Error(), "still holds this claim") {
		t.Fatalf("a second launch of a held claim = %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.prepare(t); err != nil {
		t.Fatalf("a launch after the first one closed: %v", err)
	}
}

//nolint:paralleltest // It starts a process, which while it is being started shares each launch lock that a test beside it has open.
func TestPrepareEndsWithItsContextAlthoughCodexIgnoresTheInterrupt(t *testing.T) {
	f := newCodexFixture(t)
	started := filepath.Join(f.home, "started")
	f.cfg.Codex = filepath.Join(f.home, "codex")
	if err := os.WriteFile(f.cfg.Codex, []byte("#!/bin/sh\ntrap '' INT\n: > "+started+"\nexec sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.cfg.start = nil
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() {
		_, err := Prepare(ctx, f.cfg)
		ended <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stand-in for Codex never started")
		}
	}
	cancel()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("a cancelled preparation answered %v", err)
		}
	case <-time.After(5 * nativeStopGrace):
		t.Fatal("a cancelled preparation never ended, and it keeps the claim's lock")
	}
	f.cfg.start, f.cfg.ThreadFile = f.start, filepath.Join(f.home, "thread-8.json")
	if _, err := f.prepare(t); err != nil {
		t.Fatalf("the next launch of the claim: %v", err)
	}
}

type countedStream struct {
	io.ReadWriteCloser
	closes atomic.Int32
}

func (s *countedStream) Close() error {
	s.closes.Add(1)
	return s.ReadWriteCloser.Close()
}

func TestPrepareEndsItsCodexOnceAlthoughTwoAskForIt(t *testing.T) {
	t.Parallel()
	f := newCodexFixture(t)
	client, server := net.Pipe()
	t.Cleanup(func() { _ = server.Close() })
	stream := &countedStream{ReadWriteCloser: client}
	f.cfg.start = func(context.Context) (io.ReadWriteCloser, error) { return stream, nil }
	ctx, cancel := context.WithCancel(t.Context())
	native, err := startNative(ctx, f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	for deadline := time.Now().Add(10 * time.Second); stream.closes.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the end of the context does not end Codex")
		}
	}
	if err := native.stop(); err != nil {
		t.Fatal(err)
	}
	if closes := stream.closes.Load(); closes != 1 {
		t.Fatalf("Codex was ended %d times, and a second wait for one process never returns", closes)
	}
}

func TestPrepareFailsWhereCodexCannotReadTheConversation(t *testing.T) {
	t.Parallel()
	f := newCodexFixture(t)
	first, err := f.prepare(t)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	f.cfg.ThreadFile, f.cfg.ResumeMarker = filepath.Join(f.home, "thread-8.json"), f.cfg.ThreadFile
	f.cfg.ResumeThreadID, f.cfg.ResumeTranscript = rootThread, f.openedPath
	f.refuse = "thread/read"
	if again, err := f.prepare(t); err == nil {
		t.Fatalf("a conversation that Codex cannot read reopens in %s", again.Dir)
	}
}

func TestPrepareReopensAConversationWhereItWasLast(t *testing.T) {
	t.Parallel()
	for name, last := range map[string]string{"another checkout": "widgets", "a checkout that is gone": "gone"} {
		f := newCodexFixture(t)
		first, err := f.prepare(t)
		if err != nil {
			t.Fatal(err)
		}
		if first.Dir != f.cfg.Dir {
			t.Fatalf("a new conversation opens in %q, want %q", first.Dir, f.cfg.Dir)
		}
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
		checkout := filepath.Join(filepath.Dir(f.home), "widgets")
		if err := os.Mkdir(checkout, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFixture(t, filepath.Join(checkout, "AGENTS.md"), "the guide of widgets\n")
		f.lastDir = filepath.Join(filepath.Dir(f.home), last)
		f.cfg.ThreadFile = filepath.Join(f.home, "thread-8.json")
		f.cfg.ResumeMarker = filepath.Join(f.home, "thread-7.json")
		f.cfg.ResumeThreadID, f.cfg.ResumeTranscript = rootThread, f.openedPath
		again, err := f.prepare(t)
		if err != nil {
			t.Fatal(err)
		}
		want, guide := checkout, "the guide of widgets\n"
		if last == "gone" {
			want, guide = f.cfg.Dir, ""
		}
		if again.Dir != want {
			t.Errorf("%s: the conversation reopens in %q, want %q", name, again.Dir, want)
		}
		if got, _ := os.ReadFile(filepath.Join(f.home, homeGuide)); string(got) != guide {
			t.Errorf("%s: the home's guide is %q, want %q", name, got, guide)
		}
		config, err := os.ReadFile(filepath.Join(f.home, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		if quoted, _ := json.Marshal(want); !strings.Contains(string(config), "[projects."+string(quoted)+"]\ntrust_level = \"untrusted\"") {
			t.Errorf("%s: %s is not recorded as untrusted:\n%s", name, want, config)
		}
	}
}

func TestPrepareEndsWithItsContext(t *testing.T) {
	t.Parallel()
	f := newCodexFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	client, server := net.Pipe()
	t.Cleanup(func() { _ = server.Close() })
	f.cfg.start = func(context.Context) (io.ReadWriteCloser, error) { return client, nil }
	go func() {
		_, _ = bufio.NewReader(server).ReadString('\n')
		cancel()
	}()
	if _, err := Prepare(ctx, f.cfg); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled preparation answered %v", err)
	}
}
