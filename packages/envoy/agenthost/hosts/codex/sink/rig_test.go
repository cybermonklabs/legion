package sink

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/hooks"
	"github.com/sjawhar/envoy/agentsession"
)

const thread = "01a2d632-164d-79d1-afc4-630657f30534"

const repeatMark = "This may be a repeat: you or another session may have handled this message already."

const queueFull = "Error: failed to queue session message: thread/queue/add failed: queue cannot contain more than 100 submissions (code -32600)\n"

type rig struct {
	t       *testing.T
	data    string
	home    string
	rollout string

	mu       sync.Mutex
	now      time.Time
	calls    []Command
	answer   func(n int, c Command) (Exit, error)
	queued   []Queued
	queueErr error
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root := t.TempDir()
	r := &rig{t: t, data: filepath.Join(root, "plugin-data"), home: filepath.Join(root, "codex-home"), now: time.UnixMilli(1_798_900_000_000)}
	r.rollout = filepath.Join(r.home, "sessions", "2027", "01", "02", "rollout-2027-01-02T11-38-56-"+thread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(r.rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	r.answer = func(int, Command) (Exit, error) { return Exit{}, nil }
	return r
}

func (r *rig) config() Config {
	return Config{
		PluginData: r.data, Thread: thread, Rollout: r.rollout, CodexHome: r.home,
		Executable: "/opt/codex/bin/codex", Env: []string{"PATH=/usr/bin:/bin"},
		Run: r.run, Queue: r.list, Now: r.clock, Poll: 2 * time.Millisecond, LandWithin: 10 * time.Second,
	}
}

func (r *rig) open(cfg Config) *Sink {
	r.t.Helper()
	s, err := New(cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = s.Close() })
	return s
}

func (r *rig) run(_ context.Context, c Command) (Exit, error) {
	r.mu.Lock()
	r.calls = append(r.calls, c)
	n, answer := len(r.calls), r.answer
	r.mu.Unlock()
	return answer(n, c)
}

func (r *rig) list(context.Context, string) ([]Queued, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.queued), r.queueErr
}

func (r *rig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *rig) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(d)
}

func (r *rig) runs() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *rig) messages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.calls {
		out = append(out, messageOf(c))
	}
	return out
}

func messageOf(c Command) string {
	for _, arg := range c.Args {
		if text, ok := strings.CutPrefix(arg, "--message="); ok {
			return text
		}
	}
	return ""
}

func (r *rig) append(lines ...string) {
	r.t.Helper()
	file, err := os.OpenFile(r.rollout, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	defer file.Close()
	for _, line := range lines {
		if _, err := file.WriteString(line + "\n"); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *rig) stamp() string { return r.clock().UTC().Format("2006-01-02T15:04:05.000Z") }

func row(value any) string {
	line, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(line)
}

func (r *rig) turnStarted(turn string) string {
	return row(map[string]any{"timestamp": r.stamp(), "type": "event_msg", "payload": map[string]any{"type": "task_started", "turn_id": turn, "model_context_window": 258400}})
}

func (r *rig) turnCompleted(turn string) string {
	return row(map[string]any{"timestamp": r.stamp(), "type": "event_msg", "payload": map[string]any{"type": "task_complete", "turn_id": turn, "last_agent_message": "done"}})
}

func (r *rig) userInput(text string) string {
	return row(map[string]any{"timestamp": r.stamp(), "type": "response_item", "payload": map[string]any{
		"type": "message", "id": "msg_user", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}},
		"internal_chat_message_metadata_passthrough": map[string]any{"content_item_kinds": []string{"user.text"}},
	}})
}

func (r *rig) hookContext(text string) string {
	return row(map[string]any{"timestamp": r.stamp(), "type": "response_item", "payload": map[string]any{
		"type": "message", "id": "msg_hook", "role": "developer", "content": []any{map[string]any{"type": "input_text", "text": text}},
		"internal_chat_message_metadata_passthrough": map[string]any{"content_item_kinds": []string{"hooks.additional_context"}},
	}})
}

func (r *rig) inbox(lane string) string { return filepath.Join(r.data, "codex-inbox", thread, lane) }

func (r *rig) files(lane string) []string {
	entries, err := os.ReadDir(r.inbox(lane))
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			names = append(names, entry.Name())
		}
	}
	return names
}

func (r *rig) item(lane, name string) map[string]any {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.inbox(lane), name))
	if err != nil {
		r.t.Fatal(err)
	}
	var item map[string]any
	if err := json.Unmarshal(data, &item); err != nil {
		r.t.Fatal(err)
	}
	return item
}

func (r *rig) runHook() string {
	r.t.Helper()
	input, err := json.Marshal(map[string]any{
		"session_id": thread, "turn_id": "turn-1", "transcript_path": r.rollout, "cwd": r.home,
		"hook_event_name": "PostToolUse", "model": "standin-model", "permission_mode": "bypassPermissions",
		"tool_name": "Bash", "tool_input": map[string]any{"command": "true"}, "tool_response": "", "tool_use_id": "call_1",
	})
	if err != nil {
		r.t.Fatal(err)
	}
	env := map[string]string{"PLUGIN_DATA": r.data, "CODEX_PID": strconv.Itoa(os.Getpid())}
	lookup := func(name string) (string, bool) { value, ok := env[name]; return value, ok }
	var out, diag bytes.Buffer
	if err := hooks.Run(context.Background(), []string{"codex-tool-hook"}, agentsession.Codex, lookup, bytes.NewReader(input), &out, &diag, nil); err != nil {
		r.t.Fatalf("the prompt hook failed: %v\n%s", err, diag.String())
	}
	if out.Len() == 0 {
		return ""
	}
	var answer struct {
		Output struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &answer); err != nil {
		r.t.Fatalf("the prompt hook wrote %q: %v", out.String(), err)
	}
	return answer.Output.Context
}

func (r *rig) hookItems(context string) []string {
	r.t.Helper()
	sum := sha256.Sum256([]byte(context))
	data, err := os.ReadFile(filepath.Join(r.data, "codex-inbox", thread, "contexts", hex.EncodeToString(sum[:])+".json"))
	if err != nil {
		r.t.Fatal(err)
	}
	var kept struct {
		Items []struct {
			Content string `json:"content"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &kept); err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, item := range kept.Items {
		out = append(out, item.Content)
	}
	return out
}

type told struct {
	mu       sync.Mutex
	statuses []string
}

func (t *told) settled(e abi.Evidence) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.statuses = append(t.statuses, e.Status)
}

func (t *told) all() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.statuses)
}

func (t *told) count(status string) int {
	n := 0
	for _, each := range t.all() {
		if each == status {
			n++
		}
	}
	return n
}

func (t *told) onlyWaiting() bool {
	for _, each := range t.all() {
		if each != "waiting" {
			return false
		}
	}
	return true
}

func message(id, text string) abi.Message {
	return abi.Message{ID: id, At: "2027-01-02T14:00:00Z", From: "agent:sender-1", Topic: "notifications.agent.session-a", Text: text, State: "waiting"}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func stays(t *testing.T, what string, holds func() bool) {
	t.Helper()
	deadline := time.Now().Add(150 * time.Millisecond)
	for {
		if !holds() {
			t.Fatalf("%s no longer holds", what)
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func killed(int, Command) (Exit, error) { return Exit{Code: -1, Signal: "killed"}, nil }

func uuidV7At(at time.Time) string {
	stamp := fmt.Sprintf("%012x", at.UnixMilli())
	return stamp[:8] + "-" + stamp[8:] + "-7abc-8def-0123456789ab"
}
