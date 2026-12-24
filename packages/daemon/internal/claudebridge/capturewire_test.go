package claudebridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
)

const settledUUID = "77777777-7777-4777-8777-777777777777"

func (r *rig) end() {
	r.t.Helper()
	r.stopped()
	wait := rigWait(r.t)
	select {
	case code := <-r.done:
		r.done <- code
	case <-time.After(wait):
		r.t.Fatalf("the bridge did not end within %s of its stop; the bridge logged:\n%s", wait, r.log)
	}
}

func (r *rig) recordedEnv(name string) string {
	r.t.Helper()
	var value string
	r.waitFor("Claude Code to record "+name, func() bool {
		lines := strings.Split(r.recorded(), "\n")
		for _, line := range lines[:len(lines)-1] {
			if v, ok := strings.CutPrefix(line, "env "+name+"="); ok {
				value = v
				return true
			}
		}
		return false
	})
	return value
}

func TestClaudeCodesModelCallsGoThroughTheCapture(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		paths = append(paths, req.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	for _, row := range []struct {
		name               string
		extra              []string
		noProxy, lowerCase string
	}{
		{name: "no proxy settings", extra: []string{"NO_PROXY=", "no_proxy="}, noProxy: "127.0.0.1", lowerCase: "127.0.0.1"},
		{name: "inherited proxy settings",
			extra:   []string{"NO_PROXY=internal.example", "no_proxy=.corp,localhost", "HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9"},
			noProxy: "internal.example,127.0.0.1", lowerCase: ".corp,localhost,127.0.0.1"},
		{name: "loopback already excluded", extra: []string{"NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1,.corp"},
			noProxy: "127.0.0.1", lowerCase: "127.0.0.1,.corp"},
	} {
		t.Run(row.name, func(t *testing.T) {
			mu.Lock()
			paths = nil
			mu.Unlock()
			extra := append([]string{"ANTHROPIC_BASE_URL=" + upstream.URL + "/prefix"}, row.extra...)
			r := journalRig(t, &journalFiles{}, nil, append(extra, readAhead...), nil, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			base := r.recordedEnv("ANTHROPIC_BASE_URL")
			if host, ok := strings.CutPrefix(base, "http://127.0.0.1:"); !ok || strings.Contains(host, "/") || base == upstream.URL {
				t.Fatalf("Claude Code's ANTHROPIC_BASE_URL is %q, want the capture's loopback listener, not the provider %s", base, upstream.URL)
			}
			if got := r.recordedEnv("NO_PROXY"); got != row.noProxy {
				t.Fatalf("NO_PROXY = %q, want %q", got, row.noProxy)
			}
			if got := r.recordedEnv("no_proxy"); got != row.lowerCase {
				t.Fatalf("no_proxy = %q, want %q", got, row.lowerCase)
			}
			inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,model,echo,assistant,completed,result:self:1"))
			r.takenOnceSynced(inbox, "send")
			if !strings.Contains(r.recorded(), `model 200 {"ok":true}`) {
				t.Fatalf("Claude Code's model call did not reach the provider through the capture:\n%s", r.recorded())
			}
			mu.Lock()
			got := slices.Clone(paths)
			mu.Unlock()
			if len(got) != 1 || got[0] != "/prefix/v1/messages" {
				t.Fatalf("the provider saw %v, want one call to /prefix/v1/messages", got)
			}
			var captureID string
			var handoverSeq uint64
			responded := false
			for _, record := range r.journal() {
				switch {
				case record.Kind == JournalCaptureStart:
					captureID = record.CaptureID
				case record.Kind == JournalHandover && record.UUID == dispatchUUID:
					if record.CaptureID == "" || record.CaptureID != captureID {
						t.Fatalf("the hand-over names capture %q, want the started one %q", record.CaptureID, captureID)
					}
					handoverSeq = record.Seq
				case record.Kind == JournalResponse && record.CaptureID == captureID && record.Seq > handoverSeq && handoverSeq != 0:
					responded = true
				}
			}
			if !responded {
				t.Fatalf("the journal holds no response of capture %q after the hand-over: %+v", captureID, r.journal())
			}
		})
	}
}

const toolModelArg = "fake-claude-tool-model"

func init() {
	if len(os.Args) == 3 && os.Args[1] == toolModelArg {
		os.Exit(toolModelCalls(os.Args[2]))
	}
}

func startToolModel(gate string) bool {
	cmd := exec.Command(os.Args[0], toolModelArg, gate)
	first, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return false
	}
	_, err = io.Copy(io.Discard, first)
	return err == nil && cmd.Process.Release() == nil
}

func toolModelCalls(gate string) int {
	call := func(when string) {
		resp, err := http.Post(os.Getenv("ANTHROPIC_BASE_URL")+"/v1/messages", "application/json", strings.NewReader(`{"model":"fake"}`))
		if err == nil {
			var body []byte
			body, err = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err == nil {
				_ = fakeRecord(fmt.Sprintf("tool model %s %d %s", when, resp.StatusCode, body))
				return
			}
		}
		_ = fakeRecord("tool model " + when + " failed: " + err.Error())
	}
	_ = fakeRecord("tool env ANTHROPIC_BASE_URL=" + os.Getenv("ANTHROPIC_BASE_URL"))
	call("during")
	_ = os.Stdout.Close()
	deadline, err := time.Parse(time.RFC3339Nano, os.Getenv(fakeClaudeGateDeadlineEnv))
	if err != nil {
		_ = fakeRecord("tool gate has no deadline: " + err.Error())
		return 1
	}
	for os.Remove(filepath.Join(filepath.Dir(os.Getenv("FAKE_CLAUDE_RECORD")), gate)) != nil {
		if time.Now().After(deadline) {
			_ = fakeRecord("tool gate " + gate + " never opened")
			return 1
		}
		time.Sleep(10 * time.Millisecond)
	}
	call("after")
	return 0
}

func TestAToolsModelCallGoesThroughTheCaptureAndFailsOnceTheBridgeEnds(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	r := journalRig(t, &journalFiles{}, nil, append([]string{"ANTHROPIC_BASE_URL=" + upstream.URL}, readAhead...), nil,
		"-p", "--resume", sessionID)
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "tool-after-end"), nil, 0o600) })
	inbox := r.dialInbox()
	base := r.recordedEnv("ANTHROPIC_BASE_URL")
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,toolmodel:tool-after-end,echo,assistant,completed,result:self:1"))
	r.takenOnceSynced(inbox, "send")
	if recorded := r.recorded(); !strings.Contains(recorded, "\ntool env ANTHROPIC_BASE_URL="+base+"\n") ||
		!strings.Contains(recorded, `tool model during 200 {"ok":true}`) {
		t.Fatalf("the tool did not call the model through the capture %s it inherited:\n%s", base, recorded)
	}
	var captureID string
	var handoverSeq uint64
	responded := false
	for _, record := range r.journal() {
		switch {
		case record.Kind == JournalCaptureStart:
			captureID = record.CaptureID
		case record.Kind == JournalHandover && record.UUID == dispatchUUID:
			handoverSeq = record.Seq
		case record.Kind == JournalResponse && record.CaptureID == captureID && handoverSeq != 0 && record.Seq > handoverSeq:
			responded = true
		}
	}
	if !responded {
		t.Fatalf("the journal holds no response of capture %q after the hand-over: %+v", captureID, r.journal())
	}
	r.end()
	r.release("tool-after-end")
	r.waitFor("the tool's call after the bridge ended", func() bool { return strings.Contains(r.recorded(), "tool model after ") })
	if recorded := r.recorded(); !strings.Contains(recorded, `tool model after failed: Post "`+base+`/v1/messages"`) {
		t.Fatalf("the tool's call through %s after the bridge ended did not fail:\n%s", base, recorded)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("the provider saw %d calls, want the tool's one call while the bridge ran", n)
	}
}

func TestAHandoverWaitingOnTheCaptureKeepsReadingClaudeCodesOutput(t *testing.T) {
	const answerBytes = 48 << 20
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		chunk := bytes.Repeat([]byte("a"), 1<<20)
		for range answerBytes / len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	r := journalRig(t, &journalFiles{}, nil, append([]string{"ANTHROPIC_BASE_URL=" + upstream.URL}, readAhead...), nil,
		"-p", "--resume", sessionID)
	defer func() {
		if t.Failed() {
			_ = os.WriteFile(filepath.Join(filepath.Dir(r.record), "reread"), nil, 0o600)
		}
	}()
	first := r.dialInbox()
	first.writeLine(marked("first", dispatchUUID,
		"script queued,started,init,model:hold,gate:queued,echo,gate:reread,assistant,completed,result:self:1,flood:400,readmodel"))
	r.waitFor("the model call's answer to start", func() bool { return strings.Contains(r.recorded(), "model 200 held") })
	journal := claudelaunch.JournalPath(filepath.Dir(r.record), sessionID)
	var size int64
	var grew time.Time
	r.waitFor("the capture's write of the answer to stall", func() bool {
		info, err := os.Stat(journal)
		if err != nil {
			return false
		}
		if info.Size() != size {
			size, grew = info.Size(), time.Now()
			return false
		}
		return size > 8<<20 && time.Since(grew) > time.Second
	})
	const laterUUID = settledUUID
	later := r.dialInbox()
	later.writeLine(marked("later", laterUUID, "script queued,started,init,echo,assistant,completed,result:self:1"))
	r.logged("Envoy delivery later waits for the next step")
	r.release("queued")
	r.waitFor("a read of the transcript that finds the first Send's row", func() bool {
		return regexp.MustCompile(`read [1-9][0-9]* bytes of the native transcript`).MatchString(r.log.String())
	})
	later.noAnswer()
	r.release("reread")
	r.waitFor("the later frame to reach Claude Code", func() bool { return r.writes(laterUUID) == 1 })
	recorded := r.recorded()
	flooded, written := strings.Index(recorded, "flooded 400"), strings.Index(recorded, `"uuid":"`+laterUUID+`"`)
	if flooded < 0 || written < flooded {
		t.Fatalf("want Claude Code's output read before the later frame was written:\n%s", recorded)
	}
	r.takenOnceSynced(later, "later")
	r.waitFor("Claude Code to read the whole answer", func() bool { return strings.Contains(r.recorded(), "model read 50331648") })
}

func TestARestartReplaysAHandoverNoModelAnswerFollowedAfterACompaction(t *testing.T) {
	for _, store := range []bool{false, true} {
		t.Run(map[bool]string{false: "local file", true: "launcher's store"}[store], func(t *testing.T) {
			sink := &journalStore{}
			var mu sync.Mutex
			var synced []string
			configure := func(cfg *Config) {
				cfg.journalFile, cfg.JournalSink, cfg.rewriteEvery = (&journalFiles{}).open, sink, 1
				cfg.syncTranscript = func(file *os.File) error {
					err := file.Sync()
					mu.Lock()
					defer mu.Unlock()
					synced = append(synced, file.Name())
					return err
				}
			}
			first := startRigWith(t, readAhead, nil, configure, "-p", "--resume", sessionID)
			config := filepath.Dir(first.record)
			settled := first.dialInbox()
			settled.writeLine(InboxDelivery{ID: "settled", UUID: settledUUID, Content: "script queued,started,init,row,assistant,completed,result:other:1"})
			first.stepEnds()
			if got := settled.answer(); got != (InboxAnswer{ID: "settled", OK: true}) {
				t.Fatalf("the settled delivery was answered %+v, want taken by its row", got)
			}
			first.waitFor("the fsync of the configuration directory", func() bool {
				mu.Lock()
				defer mu.Unlock()
				return slices.Contains(synced, config)
			})
			send := first.dialInbox()
			line := marked("send", dispatchUUID, "script queued,started,gate:go,echo,assistant,completed,result:self:1")
			send.writeLine(line)
			first.waitFor("Claude Code to read the Send", func() bool { return first.writes(dispatchUUID) == 1 })
			within(t, first, "the rewrite to drop the settled delivery", func() bool {
				return first.journalHolds(JournalHandover, settledUUID) == nil && first.journalHolds(JournalHandover, dispatchUUID) != nil
			})
			first.end()
			kinds := func(records []JournalRecord) (start, handover bool) {
				for _, record := range records {
					start = start || record.Kind == JournalCaptureStart
					handover = handover || record.Kind == JournalHandover && record.UUID == dispatchUUID
				}
				return start, handover
			}
			if start, handover := kinds(first.journal()); !start || !handover {
				t.Fatalf("the rewritten file lost the capture's start (%v) or the hand-over (%v)", start, handover)
			}
			if store {
				if start, handover := kinds(sink.stored(t)); !start || !handover {
					t.Fatalf("the store lost the capture's start (%v) or the hand-over (%v)", start, handover)
				}
				if err := os.Remove(claudelaunch.JournalPath(config, sessionID)); err != nil {
					t.Fatal(err)
				}
			}
			second := startRigWith(t, append([]string{"CLAUDE_CONFIG_DIR=" + config}, readAhead...), nil, configure,
				"-p", "--resume", sessionID)
			resubmitted := second.dialInbox()
			resubmitted.writeLine(line)
			second.logged("the restart hands attempt " + dispatchUUID + " over once more")
			second.release("go")
			second.takenOnceSynced(resubmitted, "send")
			second.stepEnds()
			second.quiet()
			want, err := userLine("script queued,started,gate:go,echo,assistant,completed,result:self:1", nil, dispatchUUID)
			if err != nil {
				t.Fatal(err)
			}
			if n := second.writes(dispatchUUID); n != 1 || !strings.Contains(second.recorded(), "in "+string(bytes.TrimRight(want, "\n"))) {
				t.Fatalf("the restarted Claude Code read the Send %d times, want the recorded line once:\n%s", n, second.recorded())
			}
		})
	}
}

func TestTheCaptureStartsOnlyWhereEveryModelCallGoesThroughIt(t *testing.T) {
	write := func(t *testing.T, path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setURL := func(t *testing.T, path, url string) {
		t.Helper()
		write(t, path, `{"env":{"ANTHROPIC_BASE_URL":"`+url+`"}}`)
	}
	var mu sync.Mutex
	var paths []string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		paths = append(paths, req.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer provider.Close()
	envURL, named := provider.URL+"/env", provider.URL+"/named"
	lower := func(tier string) string { return provider.URL + "/lower-" + tier }
	type layout struct{ config, project string }
	user := func(at layout) string { return filepath.Join(at.config, "settings.json") }
	project := func(at layout) string { return filepath.Join(at.project, ".claude", "settings.json") }
	local := func(at layout) string { return filepath.Join(at.project, ".claude", "settings.local.json") }
	for _, row := range []struct {
		name    string
		extra   []string
		prepare func(t *testing.T, at layout) []string
		via     string
		keeps   []string
		why     string
	}{
		{name: "a switch in the environment", extra: []string{"CLAUDE_CODE_USE_FOUNDRY=1"}, why: "CLAUDE_CODE_USE_FOUNDRY"},
		{name: "a Unix socket in the environment", extra: []string{"ANTHROPIC_UNIX_SOCKET=/run/coverage/anthropic.sock"}, why: "ANTHROPIC_UNIX_SOCKET"},
		{name: "--setting-sources on the command line", why: "--setting-sources",
			prepare: func(t *testing.T, at layout) []string {
				setURL(t, user(at), named)
				return []string{"--setting-sources", "user,project"}
			}},
		{name: "a switch read as off", extra: []string{"CLAUDE_CODE_USE_BEDROCK=0", "CLAUDE_CODE_USE_VERTEX=false"}, via: envURL},
		{name: "user settings set the base URL", via: named,
			prepare: func(t *testing.T, at layout) []string { setURL(t, user(at), named); return nil }},
		{name: "project settings set the base URL", via: named,
			prepare: func(t *testing.T, at layout) []string { setURL(t, project(at), named); return nil }},
		{name: "local settings set the base URL", via: named,
			prepare: func(t *testing.T, at layout) []string { setURL(t, local(at), named); return nil }},
		{name: "a --settings file sets the base URL", via: named,
			keeps: []string{`"cleanupPeriodDays":12345678901234567890`, `"model":"claude-opus-test"`, `"LEGION_TEST_KEPT":"kept"`},
			prepare: func(t *testing.T, at layout) []string {
				path := filepath.Join(at.config, "flag-settings.json")
				write(t, path, `{"model":"claude-opus-test","cleanupPeriodDays":12345678901234567890,"env":{"ANTHROPIC_BASE_URL":"`+named+`","LEGION_TEST_KEPT":"kept"}}`)
				return []string{"--settings", path}
			}},
		{name: "--settings JSON sets the base URL", via: named, keeps: []string{`"model":"claude-opus-test"`},
			prepare: func(t *testing.T, at layout) []string {
				return []string{`--settings={"model":"claude-opus-test","env":{"ANTHROPIC_BASE_URL":"` + named + `"}}`}
			}},
		{name: "local settings win over project and user settings", via: named,
			prepare: func(t *testing.T, at layout) []string {
				setURL(t, user(at), lower("user"))
				setURL(t, project(at), lower("project"))
				setURL(t, local(at), named)
				return nil
			}},
		{name: "project settings win over user settings", via: named,
			prepare: func(t *testing.T, at layout) []string {
				setURL(t, user(at), lower("user"))
				setURL(t, project(at), named)
				return nil
			}},
		{name: "flag settings win over local, project and user settings", via: named,
			prepare: func(t *testing.T, at layout) []string {
				setURL(t, user(at), lower("user"))
				setURL(t, project(at), lower("project"))
				setURL(t, local(at), lower("local"))
				path := filepath.Join(at.config, "flag-settings.json")
				setURL(t, path, named)
				return []string{"--settings", path}
			}},
		{name: "managed settings set the base URL", why: "managed-settings.json sets ANTHROPIC_BASE_URL",
			prepare: func(t *testing.T, at layout) []string {
				setURL(t, user(at), named)
				setURL(t, filepath.Join(managedSettingsDir, "managed-settings.json"), lower("managed"))
				return nil
			}},
		{name: "a managed drop-in sets the base URL", why: "10-base.json sets ANTHROPIC_BASE_URL",
			prepare: func(t *testing.T, at layout) []string {
				setURL(t, filepath.Join(managedSettingsDir, "managed-settings.d", "10-base.json"), lower("managed"))
				return nil
			}},
		{name: "the global config sets the base URL", via: named,
			prepare: func(t *testing.T, at layout) []string {
				setURL(t, filepath.Join(at.config, ".claude.json"), named)
				return nil
			}},
		{name: "user settings win over the global config", via: named,
			prepare: func(t *testing.T, at layout) []string {
				setURL(t, filepath.Join(at.config, ".claude.json"), lower("global"))
				setURL(t, user(at), named)
				return nil
			}},
		{name: "user settings turn a switch on", why: "sets CLAUDE_CODE_USE_VERTEX",
			prepare: func(t *testing.T, at layout) []string {
				write(t, user(at), `{"env":{"CLAUDE_CODE_USE_VERTEX":"true"}}`)
				return nil
			}},
		{name: "a --settings file turns a switch on", why: "sets CLAUDE_CODE_USE_BEDROCK",
			prepare: func(t *testing.T, at layout) []string {
				path := filepath.Join(at.config, "flag-settings.json")
				write(t, path, `{"env":{"CLAUDE_CODE_USE_BEDROCK":true}}`)
				return []string{"--settings", path}
			}},
		{name: "an unreadable settings file", why: "cannot be read",
			prepare: func(t *testing.T, at layout) []string {
				if err := os.MkdirAll(user(at), 0o700); err != nil {
					t.Fatal(err)
				}
				return nil
			}},
		{name: "the directory's and its repository root's local settings name different URLs", why: "set different ANTHROPIC_BASE_URLs",
			prepare: func(t *testing.T, at layout) []string {
				root := t.TempDir()
				if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
					t.Fatal(err)
				}
				dir := filepath.Join(root, "sub")
				setURL(t, local(layout{project: root}), lower("root"))
				setURL(t, local(layout{project: dir}), named)
				t.Chdir(dir)
				return nil
			}},
		{name: "a settings URL that carries a credential", why: "may carry none",
			prepare: func(t *testing.T, at layout) []string {
				setURL(t, user(at), strings.Replace(named, "http://", "http://someone:secret@", 1))
				return nil
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			managed := managedSettingsDir
			managedSettingsDir = t.TempDir()
			t.Cleanup(func() { managedSettingsDir = managed })
			mu.Lock()
			paths = nil
			mu.Unlock()
			script := sendScript
			if row.via != "" {
				script = "script queued,started,init,model,echo,assistant,completed,result:self:1"
			}
			var argv []string
			var config string
			r := startRigWith(t, append(append([]string{"ANTHROPIC_BASE_URL=" + envURL}, row.extra...), readAhead...), nil,
				func(cfg *Config) {
					cfg.journalFile = (&journalFiles{}).open
					config = envValue(cfg.Env, "CLAUDE_CONFIG_DIR")
					if row.prepare != nil {
						cfg.Argv = append(cfg.Argv, row.prepare(t, layout{config: config, project: dir})...)
					}
					argv = cfg.Argv
				}, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			base := r.recordedEnv("ANTHROPIC_BASE_URL")
			inbox.writeLine(marked("send", dispatchUUID, script))
			r.takenOnceSynced(inbox, "send")
			handover := r.journalHolds(JournalHandover, dispatchUUID)
			if handover == nil {
				t.Fatal("no hand-over recorded")
			}
			if row.via == "" {
				if base != envURL || handover.CaptureID != "" || r.journalHolds(JournalCaptureStart, "") != nil {
					t.Fatalf("a capture ran though a call could bypass it: ANTHROPIC_BASE_URL %q, hand-over capture %q", base, handover.CaptureID)
				}
				if own := "argv " + strings.Join(argv[1:], " ") + "\n"; !strings.Contains(r.recorded(), own) {
					t.Fatalf("Claude Code's command line is not the bridge's own %q:\n%s", own, r.recorded())
				}
				r.logged("Claude Code calls its model directly")
				if !strings.Contains(r.log.String(), row.why) {
					t.Fatalf("the bridge's log does not name %q:\n%s", row.why, r.log)
				}
				return
			}
			if base == envURL || handover.CaptureID == "" {
				t.Fatalf("no capture ran: ANTHROPIC_BASE_URL %q, hand-over capture %q; the bridge logged:\n%s", base, handover.CaptureID, r.log)
			}
			settings, raw, path := passedSettings(t, r.recorded(), config)
			if got := settings.Env["ANTHROPIC_BASE_URL"]; got != base {
				t.Errorf("the --settings Claude Code got names ANTHROPIC_BASE_URL %q, want the capture's %q: %s", got, base, raw)
			}
			for _, name := range providerSwitches {
				if got, ok := settings.Env[name]; !ok || switchOn(fmt.Sprint(got)) {
					t.Errorf("the --settings Claude Code got leaves %s at %v, want it off: %s", name, got, raw)
				}
			}
			for _, kept := range row.keeps {
				if !strings.Contains(raw, kept) {
					t.Errorf("the --settings Claude Code got lacks the bridge's own %s: %s", kept, raw)
				}
			}
			if !strings.Contains(r.recorded(), `model 200 {"ok":true}`) {
				t.Fatalf("Claude Code's model call did not reach the provider through the capture:\n%s", r.recorded())
			}
			mu.Lock()
			got := slices.Clone(paths)
			mu.Unlock()
			if want := strings.TrimPrefix(row.via, provider.URL) + "/v1/messages"; len(got) != 1 || got[0] != want {
				t.Fatalf("the provider saw %v, want one call to %s", got, want)
			}
			r.end()
			if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("the --settings file %s is still there once the bridge ended: %v", path, err)
			}
		})
	}
}

func passedSettings(t *testing.T, recorded, config string) (settings struct{ Env map[string]any }, raw, path string) {
	t.Helper()
	for _, line := range strings.Split(recorded, "\n") {
		args, ok := strings.CutPrefix(line, "argv ")
		if !ok {
			continue
		}
		if n := strings.Count(args, "--settings"); n != 1 {
			t.Fatalf("Claude Code got %d --settings arguments, want one: %s", n, args)
		}
		_, flag, _ := strings.Cut(args, "--settings ")
		path, _, _ = strings.Cut(flag, " ")
		if want := strings.TrimSuffix(claudelaunch.JournalPath(config, sessionID), ".jsonl") + ".settings.json"; path != want {
			t.Fatalf("Claude Code's --settings is %q, want the file %s beside the journal: %s", path, want, args)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Errorf("the --settings file %s has mode %v, want 0600", path, mode)
		}
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(text, &settings); err != nil {
			t.Fatalf("Claude Code's --settings file holds %s: %v", text, err)
		}
		return settings, string(text), path
	}
	t.Fatalf("Claude Code recorded no command line:\n%s", recorded)
	return settings, "", ""
}

func TestAUserPromptSubmitHookOfAnySettingsSourceIsForeign(t *testing.T) {
	const hook = `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"exit 0"}]}]}}`
	write := func(t *testing.T, path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name    string
		prepare func(t *testing.T, config, project string) []string
		why     string
	}{
		{name: "no settings"},
		{name: "user settings", why: "settings.json names a UserPromptSubmit hook",
			prepare: func(t *testing.T, config, project string) []string {
				write(t, filepath.Join(config, "settings.json"), hook)
				return nil
			}},
		{name: "local project settings", why: "settings.local.json names a UserPromptSubmit hook",
			prepare: func(t *testing.T, config, project string) []string {
				write(t, filepath.Join(project, ".claude", "settings.local.json"), hook)
				return nil
			}},
		{name: "a --settings file", why: "flag-settings.json names a UserPromptSubmit hook",
			prepare: func(t *testing.T, config, project string) []string {
				path := filepath.Join(config, "flag-settings.json")
				write(t, path, hook)
				return []string{"--settings", path}
			}},
		{name: "--settings JSON", why: "--settings names a UserPromptSubmit hook",
			prepare: func(t *testing.T, config, project string) []string { return []string{"--settings=" + hook} }},
		{name: "only a Stop hook",
			prepare: func(t *testing.T, config, project string) []string {
				write(t, filepath.Join(project, ".claude", "settings.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"exit 0"}]}]}}`)
				return nil
			}},
		{name: "an empty UserPromptSubmit list",
			prepare: func(t *testing.T, config, project string) []string {
				write(t, filepath.Join(config, "settings.json"), `{"hooks":{"UserPromptSubmit":[{"hooks":[]}]}}`)
				return nil
			}},
		{name: "a settings file that cannot be read", why: "cannot be read",
			prepare: func(t *testing.T, config, project string) []string {
				if err := os.MkdirAll(filepath.Join(config, "settings.json"), 0o700); err != nil {
					t.Fatal(err)
				}
				return nil
			}},
		{name: "settings that cannot be parsed", why: "cannot be parsed",
			prepare: func(t *testing.T, config, project string) []string {
				write(t, filepath.Join(config, "settings.json"), `{"hooks":`)
				return nil
			}},
		{name: "UserPromptSubmit hooks that cannot be parsed", why: "UserPromptSubmit hooks cannot be parsed",
			prepare: func(t *testing.T, config, project string) []string {
				write(t, filepath.Join(project, ".claude", "settings.json"), `{"hooks":{"UserPromptSubmit":{"hooks":"exit 0"}}}`)
				return nil
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			project, config := t.TempDir(), t.TempDir()
			t.Chdir(project)
			cfg := Config{Env: []string{"CLAUDE_CONFIG_DIR=" + config}, Argv: []string{"claude"}}
			if row.prepare != nil {
				cfg.Argv = append(cfg.Argv, row.prepare(t, config, project)...)
			}
			got := cfg.foreignPromptHook()
			if row.why == "" && got != "" || !strings.Contains(got, row.why) {
				t.Fatalf("foreignPromptHook = %q, want %q", got, row.why)
			}
		})
	}
}

func TestCaptureStartupKeepsProviderCredentialsOutOfLog(t *testing.T) {
	const secret = "query-credential-canary-5f2c"
	for _, row := range []struct {
		name, base string
		started    bool
	}{
		{name: "a provider URL with no credential", base: "http://127.0.0.1:9/v1", started: true},
		{name: "a credential in the provider URL's query", base: "http://127.0.0.1:9/v1?key=" + secret, started: true},
		{name: "a credential in a provider URL that does not parse", base: "http://127.0.0.1:9/%zz?key=" + secret},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			logged := &lockedBuffer{}
			cfg := nativeFixture(t, "")
			cfg.Argv = []string{"claude"}
			cfg.Env = append(cfg.Env, "ANTHROPIC_BASE_URL="+row.base)
			b := &bridge{cfg: cfg, log: log.New(logged, "", 0), claudeVersion: fakeClaudeVersion}
			_, _, stop := b.startCapture(context.Background(), withTestJournal(t, b))
			stop()
			text := logged.String()
			if started := strings.Contains(text, "forwards Claude Code's model calls"); started != row.started {
				t.Fatalf("the capture started: %t, want %t; the bridge logged:\n%s", started, row.started, text)
			}
			if strings.Contains(text, secret) {
				t.Fatalf("the capture startup log holds the provider URL's query credential:\n%s", text)
			}
		})
	}
}
