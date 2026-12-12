package supervise

import (
	"context"
	"errors"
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
	if len(events) != len(prompts) || len(events) == 0 {
		t.Fatalf("events = %+v, prompts = %+v", events, prompts)
	}
	if events[0].Reason != "operator task" {
		t.Fatalf("first prompt reason = %q, want operator task", events[0].Reason)
	}
	for _, event := range events {
		if event.Kind != "prompt" || event.Issue != c.Issue || event.Session != session || event.Reason == "" {
			t.Fatalf("prompt event = %+v", event)
		}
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
