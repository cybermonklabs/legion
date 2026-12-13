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
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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
		if events[i+1].Kind != "prompt_result" || events[i+1].Outcome != "sent" {
			t.Fatalf("prompt result = %+v", events[i+1])
		}
	}
}

// Every prompt names why the daemon sends it: the cause its delivery holds, in this order, the
// role's start where it holds none, and the retry it is of before it.
func TestPromptReasonNamesWhyEachTaskIsSent(t *testing.T) {
	implementing := Delivery{Phase: phase.Implementing}
	for _, tc := range []struct {
		name string
		d    Delivery
		role claim.Role
		want string
	}{
		{"a wake's reason", Delivery{Reason: "wake checks: head1 failed build"}, claim.RoleImplementer, "wake checks: head1 failed build"},
		{"a relaunch", Delivery{ID: relaunchTaskID()}, claim.RoleImplementer, "relaunch after process end"},
		{"a retro's wake", Delivery{ID: RetroWakeTaskID("outbox:7")}, claim.RoleArchitect, "retro finding"},
		{"news alone", Delivery{NewsOnly: true, Phase: phase.Implementing}, claim.RoleImplementer, "approved design news"},
		{"a person's answer", Delivery{Resume: []byte(`{}`)}, claim.RoleArchitect, "answer to a person's decision"},
		{"a production check's look", Delivery{CheckLook: CheckLook{Look: 2}}, claim.RoleTester, "production check"},
		{"a retro", Delivery{RetroRun: 3}, claim.RoleImplementer, "retro"},
		{"a phase", implementing, claim.RoleImplementer, "implementing phase task"},
		{"the tree's start of its architect", Delivery{}, claim.RoleArchitect, "architect start"},
		{"a role's start", Delivery{}, claim.RoleImplementer, "implementer start"},
		{"a reason before a phase", Delivery{Reason: "operator task", Phase: phase.Implementing}, claim.RoleImplementer, "operator task"},
		{"a provider-error retry", Delivery{Phase: phase.Implementing, ProviderErrorRetries: 1, Interrupted: true, Prompted: true},
			claim.RoleImplementer, "provider-error retry of implementing phase task"},
		{"an interrupted task", Delivery{Phase: phase.Implementing, Interrupted: true, Prompted: true}, claim.RoleImplementer,
			"interrupted implementing phase task"},
		{"a task sent again", Delivery{Phase: phase.Implementing, Prompted: true}, claim.RoleImplementer, "retry of implementing phase task"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.d.promptReason(tc.role); got != tc.want {
				t.Fatalf("promptReason = %q, want %q", got, tc.want)
			}
		})
	}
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
				events[1].Outcome != tc.want {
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
	if len(events) != 2 || events[1].Kind != "prompt_result" || events[1].Outcome != "sent" {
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

// imageRuntime is the fake runtime with a pod per issue, as the pod runtime has
// (runtime.WorkerImageReader): images is what each issue's pod runs, and an issue it does not name
// has no live pod.
type imageRuntime struct {
	*fake.Runtime
	images map[string]string
}

func (r imageRuntime) WorkerImageReference(issue string) (string, bool) {
	image, found := r.images[issue]
	return image, found
}

// A registration on the pod runtime keeps its pod's image for the launch event, and one whose
// pod's image is not read is taken all the same, its launch naming no image: the agent's plugin
// sends a refused registration no second time.
func TestRegistrationKeepsThePodsWorkerImageAndTakesAnUnreadOne(t *testing.T) {
	for _, tc := range []struct {
		name   string
		images map[string]string
		want   string
	}{
		{"read", map[string]string{"LEGION-209": "worker:v1"}, "worker:v1"},
		{"unread", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.WorkerEvent = func(context.Context, WorkerEvent) error { return nil }
			h.deps.Runtime = imageRuntime{Runtime: h.rt, images: tc.images}
			c := queuedClaim()
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.launch()
			h.connect()
			h.register()
			if got := h.store.load(h.token).SessionRun.WorkerImage; got != tc.want {
				t.Fatalf("the registered launch's image = %q, want %q", got, tc.want)
			}
		})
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

// promptEvents records each worker event a harness's machine queues as kind:reason-or-outcome.
func promptEvents(h *harness) func() []string {
	var mu sync.Mutex
	var events []string
	h.deps.WorkerEvent = func(_ context.Context, event WorkerEvent) error {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event.Kind+":"+event.Reason+event.Outcome)
		return nil
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(events)
	}
}

// A worker that acknowledges a prompt and then refuses it (Oh My Pi's refusal after the
// acknowledgement, the Claude Code bridge's busy answer) leaves a prompt whose result read sent:
// the lane records the refusal after that result and before the daemon sends the task again, whose
// own prompt and result follow it.
func TestAPromptRefusedAfterItsAcknowledgementIsRecordedBeforeTheResend(t *testing.T) {
	h := newBareHarness(t)
	events := promptEvents(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	refused := h.wantPrompts(1)[0].DeliveryID
	h.m.Wait()
	h.conn.SetStreaming(false)
	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: refused, Error: "No API key found for anthropic.",
		Outcome: runtime.OutcomePromptRefused, ConnSequence: h.conn.Sequence()})
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.wantPrompts(2)
	h.m.Wait()
	want := []string{"prompt:operator task", "prompt_result:sent", "prompt_refused:prompt_refused",
		"prompt:retry of operator task", "prompt_result:sent"}
	if got := events(); !slices.Equal(got, want) {
		t.Fatalf("worker events = %v, want %v", got, want)
	}
}

// A refusal the machine reads while the refused prompt's send is still in flight is recorded after
// that send records the prompt's result, so the result never follows the refusal it is the
// prompt of; and it is recorded so when the process is let go before the send returns, which
// forgets the send.
func TestARefusalReadDuringItsSendIsRecordedAfterTheResult(t *testing.T) {
	for _, tc := range []struct {
		name  string
		letGo bool
	}{
		{name: "the send returns", letGo: false},
		{name: "the process is let go before the send returns", letGo: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			events := promptEvents(h)
			c := queuedClaim()
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)
			gated := newGatedConn()
			h.conns.Register(h.token, gated)
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"}); err != nil {
				t.Fatal(err)
			}
			refused := waitFor(t, "the blocked prompt", gated.entered)
			gated.SetStreaming(false)
			if err := h.m.Handle(h.ctx, StreamLateRefusal{Claim: h.token, DeliveryID: refused, Error: "agent busy",
				Outcome: runtime.OutcomeAgentBusy, ConnSequence: gated.Sequence()}); err != nil {
				t.Fatal(err)
			}
			if tc.letGo {
				died := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
				if err := h.m.Handle(h.ctx, died); err != nil {
					t.Fatal(err)
				}
			}
			gated.release <- struct{}{}
			h.m.Wait()
			want := []string{"prompt:operator task", "prompt_result:sent", "prompt_refused:agent_busy"}
			if got := events(); len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
				t.Fatalf("worker events = %v, want them to begin %v", got, want)
			}
		})
	}
}

// A refusal of a prompt the lane did not record last records nothing: one of another prompt, and a
// replay of a refusal that came on a connection no older than the one the prompt went through,
// which answers an earlier send of the same task. The lane pairs a prompt's facts by their order.
func TestAReplayedRefusalOfAnEarlierSendRecordsNothing(t *testing.T) {
	h := newBareHarness(t)
	events := promptEvents(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0].DeliveryID
	h.m.Wait()
	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: "an-earlier-prompt", Error: "agent busy", ConnSequence: h.conn.Sequence()})
	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: sent, Error: "agent busy", Replayed: true, ConnSequence: h.conn.Sequence()})
	if got, want := events(), []string{"prompt:operator task", "prompt_result:sent"}; !slices.Equal(got, want) {
		t.Fatalf("worker events = %v, want %v and no refusal", got, want)
	}
}
