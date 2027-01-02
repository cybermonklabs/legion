package sink

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAppServerQueueReadsEveryPage(t *testing.T) {
	fake := t.TempDir()
	writeJSON(t, filepath.Join(fake, "app-server.json"), map[string]any{"pages": []any{
		map[string]any{"data": []any{map[string]any{"id": "q1", "clientUserMessageId": nil, "input": []any{
			map[string]any{"type": "text", "text": "first ", "text_elements": []any{}}, map[string]any{"type": "text", "text": "part"},
		}}}, "nextCursor": "c1"},
		map[string]any{"data": []any{map[string]any{"id": "q2", "clientUserMessageId": "019b8f5e-5d7a-7c3e-9a61-3c2f4e5d6a7b", "input": []any{
			map[string]any{"type": "text", "text": "second"},
		}}}, "nextCursor": nil},
	}})
	read := AppServerQueue(testExecutable(t), []string{fakeCodexVar + "=" + fake})
	got, err := read(t.Context(), thread)
	want := []Queued{{ID: "q1", Text: "first part"}, {ID: "q2", ClientID: "019b8f5e-5d7a-7c3e-9a61-3c2f4e5d6a7b", Text: "second"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("the queue reads %+v, %v; want %+v", got, err, want)
	}
	data, err := os.ReadFile(filepath.Join(fake, "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var lists []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var request struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatal(err)
		}
		if request.Method == "thread/queue/list" {
			lists = append(lists, request.Params)
		}
	}
	if len(lists) != 2 || lists[0]["threadId"] != thread || lists[1]["cursor"] != "c1" {
		t.Fatalf("the reader asked %v", lists)
	}
}

func TestAppServerQueueOfAThreadCodexDoesNotKnowIsEmpty(t *testing.T) {
	for _, tc := range []struct {
		name    string
		message string
		fails   bool
	}{
		{"thread not found", "thread not found: " + thread, false},
		{"no rollout", "failed to load thread: no rollout found for thread id " + thread, false},
		{"archived", "session " + thread + " is archived. Unarchive it first.", false},
		{"another refusal", "the queue store is locked", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := t.TempDir()
			writeJSON(t, filepath.Join(fake, "app-server.json"), map[string]any{"error": map[string]any{"code": -32600, "message": tc.message}})
			got, err := AppServerQueue(testExecutable(t), []string{fakeCodexVar + "=" + fake})(t.Context(), thread)
			if tc.fails != (err != nil) || len(got) != 0 {
				t.Fatalf("the queue reads %+v, %v", got, err)
			}
		})
	}
}

func TestRunCommandReportsHowTheRunEnded(t *testing.T) {
	for _, tc := range []struct {
		name  string
		run   fakeQueueRun
		limit time.Duration
		want  Exit
	}{
		{"accepted", fakeQueueRun{}, 0, Exit{}},
		{"refused", fakeQueueRun{Exit: 1, Stderr: queueFull}, 0, Exit{Code: 1, Stderr: queueFull}},
		{"another exit", fakeQueueRun{Exit: 3, Stdout: "partly\n", Stderr: "Error: broken pipe\n"}, 0, Exit{Code: 3, Stdout: "partly\n", Stderr: "Error: broken pipe\n"}},
		{"killed", fakeQueueRun{SleepMS: 5_000}, 200 * time.Millisecond, Exit{Code: -1, Signal: "killed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := t.TempDir()
			writeJSON(t, filepath.Join(fake, "queue.json"), tc.run)
			ctx := t.Context()
			if tc.limit > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.limit)
				defer cancel()
			}
			got, err := RunCommand(ctx, Command{Path: testExecutable(t), Args: []string{"queue", "--thread", thread, "--message=x"}, Env: []string{fakeCodexVar + "=" + fake, "CODEX_HOME=/home/codex"}})
			if err != nil || got != tc.want {
				t.Fatalf("RunCommand = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestRunCommandOfAMissingExecutableDidNotStart(t *testing.T) {
	_, err := RunCommand(t.Context(), Command{Path: filepath.Join(t.TempDir(), "codex"), Args: []string{"queue"}})
	if err == nil {
		t.Fatal("a missing executable ran")
	}
}
