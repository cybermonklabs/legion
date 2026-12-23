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
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func TestEverySentPromptQueuesItsReason(t *testing.T) {
	h := newBareHarness(t)
	var mu sync.Mutex
	var events []workerevent.Event
	h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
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
		if events[i].Kind != "prompt" || events[i].Issue != c.Issue || events[i].Session != session || events[i].Reason == "" ||
			events[i].Delivery != prompts[i/2].DeliveryID || events[i].Send != prompts[i/2].SendID {
			t.Fatalf("prompt event = %+v, want the reason, the delivery %s and the send %s", events[i], prompts[i/2].DeliveryID, prompts[i/2].SendID)
		}
		if events[i+1].Kind != "prompt_result" || events[i+1].Outcome != "sent" || events[i+1].Send != events[i].Send {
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
		{"a wait's time", Delivery{WaitID: "wait-3"}, claim.RoleImplementer, "wait due: wait-3"},
		{"a released pod's wake for a wait's time", Delivery{Reason: "wake wait_time: wait-3", WaitID: "wait-3"}, claim.RoleImplementer,
			"wake wait_time: wait-3"},
		{"a wait's task sent again", Delivery{WaitID: "wait-3", Prompted: true}, claim.RoleImplementer, "retry of wait due: wait-3"},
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
			var events []workerevent.Event
			h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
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
	var events []workerevent.Event
	h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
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
		h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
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
	// The child runs under the harness's wait, so a child that never crashes ends with the test.
	ctx, cancel := context.WithTimeout(context.Background(), helperWait(t))
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCrashDuringPromptLeavesOutcomeUnknown$")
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
	var event workerevent.Event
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
			h.deps.WorkerEvent = func(context.Context, workerevent.Event) error { return nil }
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
	h.deps.WorkerEvent = func(context.Context, workerevent.Event) error { return nil }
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

// workerFacts collects every worker event queued by a machine built from h.deps after the call; a
// test whose machine is built already copies the hook to it (h.m.deps.WorkerEvent).
func workerFacts(h *harness) func() []workerevent.Event {
	var mu sync.Mutex
	var events []workerevent.Event
	h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
		return nil
	}
	return func() []workerevent.Event {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(events)
	}
}

// A role an issue's plan defines (runtime.SpawnSpec.PlanRole) runs the model that definition gives
// it, and the launch keeps that selector for the lane's launch event (the store's
// queueClaimWorker reads Claim.SessionRun.WorkerModel); its prompts name the plan role and a
// reason, as every prompt does.
func TestAPlanDefinedRolesLaunchKeepsItsModelAndItsPromptsNameAReason(t *testing.T) {
	const planned claim.Role = "code-checker"
	h := newBareHarness(t)
	events := workerFacts(h)
	h.deps.WorkerRelease = "v1"
	h.token = claim.Token("legion-legion-legion-209-" + planned)
	h.specs.runsPlanRole("claude-opus-4-5")
	c := queuedClaim()
	c.Token, c.Role = h.token, planned
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	if run := h.claim().SessionRun; run.WorkerModel != "claude-opus-4-5" || run.WorkerRelease != "v1" {
		t.Fatalf("the launch kept %+v, want the plan's model claude-opus-4-5 and the daemon's release", run)
	}
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	got := events()
	for _, event := range got {
		if event.Role != string(planned) {
			t.Fatalf("worker event %+v names a role other than the plan's %s", event, planned)
		}
	}
	if facts, want := factsOf(got, sent.SendID), []string{"prompt:operator task", "prompt_result:sent"}; !slices.Equal(facts, want) {
		t.Fatalf("facts of the plan-defined role's send = %v, want %v", facts, want)
	}
}

// factsOf is each event of send as kind:reason-or-outcome, in the order the lane got them.
func factsOf(events []workerevent.Event, send string) []string {
	var facts []string
	for _, event := range events {
		if event.Send == send {
			facts = append(facts, event.Kind+":"+event.Reason+event.Outcome)
		}
	}
	return facts
}

// The readings of a send (sendReading).
const (
	readDelivered    = "delivered"
	readNotDelivered = "not delivered"
	readUnknown      = "unknown"
)

// sendReading is order-free: a refusal or error other than timeout or closed means not delivered;
// otherwise sent or confirmed means delivered; otherwise unknown.
func sendReading(events []workerevent.Event, send string) string {
	var took, refused bool
	for _, fact := range factsOf(events, send) {
		switch {
		case fact == "prompt_result:sent", fact == "prompt_confirmed:":
			took = true
		case fact == "prompt_result:timeout", fact == "prompt_result:closed", strings.HasPrefix(fact, "prompt:"):
		case strings.HasPrefix(fact, "prompt_result:"), strings.HasPrefix(fact, "prompt_refused:"):
			refused = true
		}
	}
	switch {
	case refused:
		return readNotDelivered
	case took:
		return readDelivered
	}
	return readUnknown
}

// delivered is whether the contract reads send as delivered (sendReading).
func delivered(events []workerevent.Event, send string) bool {
	return sendReading(events, send) == readDelivered
}

// unknown is whether the contract reads send as unknown, a send nothing says ran or did not
// (sendReading); it is false for a send the lane holds no fact of.
func unknown(events []workerevent.Event, send string) bool {
	return len(factsOf(events, send)) > 0 && sendReading(events, send) == readUnknown
}
