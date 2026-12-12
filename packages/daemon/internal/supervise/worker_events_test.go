package supervise

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestEverySentPromptQueuesItsReason(t *testing.T) {
	h := newBareHarness(t)
	var mu sync.Mutex
	var events []WorkerEvent
	h.deps.WorkerEvent = func(_ context.Context, event WorkerEvent) error {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
		return nil
	}
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateIdle)
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	h.relaunched()
	h.m.Wait()
	prompts := h.prompts()
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2*len(prompts) || len(events) == 0 {
		t.Fatalf("events = %+v, prompts = %+v", events, prompts)
	}
	for i := 0; i < len(events); i += 2 {
		if events[i].Kind != "prompt" || events[i].Issue != c.Issue || events[i].Session != session || events[i].Reason == "" {
			t.Fatalf("prompt event = %+v", events[i])
		}
		if events[i+1].Kind != "prompt_result" || workerEventOutcome(t, events[i+1]) != "sent" {
			t.Fatalf("prompt result = %+v", events[i+1])
		}
	}
}

func TestUnattributedTaskDoesNotInventAnOperatorReason(t *testing.T) {
	h := newBareHarness(t)
	var events []WorkerEvent
	h.deps.WorkerEvent = func(_ context.Context, event WorkerEvent) error {
		events = append(events, event)
		return nil
	}
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "legacy task", ID: "outbox:42"})
	if len(events) != 2 || events[0].Reason != "task (reason not recorded)" {
		t.Fatalf("events = %+v, want an unknown task reason", events)
	}
}

func workerEventOutcome(t *testing.T, event WorkerEvent) string {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	value, _ := body["outcome"].(string)
	return value
}

func TestPromptResultReportsRefusalAndTransportError(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*harness)
		want string
	}{
		{"refused", func(h *harness) { h.conn.RefusePrompt("not accepted") }, "refused"},
		{"error", func(h *harness) { h.conn.FailPrompt(errors.New("transport lost")) }, "transport lost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			var events []WorkerEvent
			h.deps.WorkerEvent = func(_ context.Context, event WorkerEvent) error {
				events = append(events, event)
				return nil
			}
			c := queuedClaim()
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)
			tc.set(h)
			h.must(RequestDeliver{Claim: h.token, Task: "the task"})
			if len(events) != 2 || events[0].Kind != "prompt" || events[1].Kind != "prompt_result" ||
				workerEventOutcome(t, events[1]) != tc.want {
				t.Fatalf("events = %+v, want prompt then result %q", events, tc.want)
			}
		})
	}
}

func TestUnreturnedPromptHasNoResult(t *testing.T) {
	h := newBareHarness(t)
	var mu sync.Mutex
	var events []WorkerEvent
	h.deps.WorkerEvent = func(_ context.Context, event WorkerEvent) error {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
		return nil
	}
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(h.token, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the blocked prompt", gated.entered)
	mu.Lock()
	if len(events) != 1 || events[0].Kind != "prompt" {
		t.Errorf("events while send is blocked = %+v, want only the prompt", events)
	}
	mu.Unlock()
	gated.release <- struct{}{}
	h.m.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 || events[1].Kind != "prompt_result" || workerEventOutcome(t, events[1]) != "sent" {
		t.Fatalf("events after send returns = %+v, want a sent result", events)
	}
}

func TestCrashDuringPromptLeavesOutcomeUnknown(t *testing.T) {
	if path := os.Getenv("WORKER_PROMPT_CRASH_EVENTS"); path != "" {
		h := newBareHarness(t)
		h.deps.WorkerEvent = func(_ context.Context, event WorkerEvent) error {
			raw, err := json.Marshal(event)
			if err != nil {
				return err
			}
			f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			defer f.Close()
			if _, err = f.Write(append(raw, '\n')); err != nil {
				return err
			}
			return f.Sync()
		}
		c := queuedClaim()
		if err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.start(c)
		h.reach(StateReady)
		gated := newGatedConn()
		h.conns.Register(h.token, gated)
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "the task"}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the blocked prompt", gated.entered)
		fmt.Println("PROMPT_BLOCKED")
		select {}
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashDuringPromptLeavesOutcomeUnknown$")
	cmd.Env = append(os.Environ(), "WORKER_PROMPT_CRASH_EVENTS="+path)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if scanner.Text() == "PROMPT_BLOCKED" {
				ready <- scanner.Text()
				return
			}
		}
		close(ready)
	}()
	if waitFor(t, "child blocked in prompt", ready) != "PROMPT_BLOCKED" {
		t.Fatal("child exited before the prompt blocked")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var event WorkerEvent
	if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &event) != nil || event.Kind != "prompt" {
		t.Fatalf("events after child crash = %q, want one prompt without a result", raw)
	}
}

func TestRegistrationRetriesAnUnreadWorkerImage(t *testing.T) {
	h := newBareHarness(t)
	attempts := 0
	h.deps.WorkerImage = func(_ context.Context, _ string) (string, error) {
		attempts++
		if attempts == 1 {
			return "", errors.New("pod image unavailable")
		}
		return "worker:v1", nil
	}
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.launch()
	h.connect()
	registration := RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract}
	if err := h.handle(registration); err == nil {
		t.Fatal("registration succeeded without its worker image")
	}
	if err := h.handle(registration); err != nil {
		t.Fatalf("retry registration: %v", err)
	}
	if attempts != 2 || h.store.load(h.token).SessionRun.WorkerImage != "worker:v1" {
		t.Fatalf("image attempts = %d, claim = %+v", attempts, h.store.load(h.token))
	}
}

func TestLaunchMetadataSurvivesDaemonRestartBeforeRegistration(t *testing.T) {
	h := newBareHarness(t)
	h.deps.WorkerEvent = func(context.Context, WorkerEvent) error { return nil }
	h.deps.WorkerRelease = "v1"
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.launch()
	h.restart()
	h.connect()
	h.register()
	stored := h.store.load(h.token)
	if stored.SessionRun.WorkerRelease != "v1" || stored.SessionRun.WorkerModel != "@default" {
		t.Fatalf("registered launch metadata = %+v", stored.SessionRun)
	}
}
