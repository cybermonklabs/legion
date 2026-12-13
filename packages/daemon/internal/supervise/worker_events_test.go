package supervise

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
		if events[i].Kind != "prompt" || events[i].Issue != c.Issue || events[i].Session != session || events[i].Reason == "" ||
			events[i].Delivery != prompts[i/2].DeliveryID {
			t.Fatalf("prompt event = %+v, want the reason and the delivery %s", events[i], prompts[i/2].DeliveryID)
		}
		if events[i+1].Kind != "prompt_result" || events[i+1].Outcome != "sent" || events[i+1].Delivery != events[i].Delivery {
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

// workerFacts collects every worker event a harness's machine queues.
func workerFacts(h *harness) func() []WorkerEvent {
	var mu sync.Mutex
	var events []WorkerEvent
	h.deps.WorkerEvent = func(_ context.Context, event WorkerEvent) error {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
		return nil
	}
	return func() []WorkerEvent {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(events)
	}
}

// factsOf is each event of delivery as kind:reason-or-outcome, in the order the lane got them.
func factsOf(events []WorkerEvent, delivery string) []string {
	var facts []string
	for _, event := range events {
		if event.Delivery == delivery {
			facts = append(facts, event.Kind+":"+event.Reason+event.Outcome)
		}
	}
	return facts
}

// delivered is the contract's reading of a prompt: its result is sent and no refusal names its
// delivery, whatever order the lane holds them in.
func delivered(events []WorkerEvent, delivery string) bool {
	facts := factsOf(events, delivery)
	return slices.Contains(facts, "prompt_result:sent") &&
		!slices.ContainsFunc(facts, func(f string) bool { return strings.HasPrefix(f, "prompt_refused:") })
}

// A worker that acknowledges a prompt and then refuses it (Oh My Pi's refusal after the
// acknowledgement, the Claude Code bridge's busy answer) leaves a prompt whose result read sent:
// the lane records the refusal by the prompt's delivery, so that prompt reads as not delivered,
// and the task sent again goes under a delivery of its own, which reads as delivered.
func TestAPromptRefusedAfterItsAcknowledgementIsRecordedByItsDelivery(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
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
	resent := h.wantPrompts(2)[1].DeliveryID
	h.m.Wait()
	got := events()
	if want := []string{"prompt:operator task", "prompt_result:sent", "prompt_refused:prompt_refused"}; !slices.Equal(factsOf(got, refused), want) {
		t.Fatalf("facts of the refused prompt = %v, want %v; all events %+v", factsOf(got, refused), want, got)
	}
	if want := []string{"prompt:retry of operator task", "prompt_result:sent"}; resent == refused || !slices.Equal(factsOf(got, resent), want) {
		t.Fatalf("facts of the task sent again (%s) = %v, want %v", resent, factsOf(got, resent), want)
	}
	if delivered(got, refused) || !delivered(got, resent) {
		t.Fatalf("delivered: refused prompt %t, resent prompt %t; want false and true", delivered(got, refused), delivered(got, resent))
	}
}

// A refusal of a prompt whose send is still in flight is recorded by that prompt's delivery
// however it falls against the send's result and the process's end: read before the send returns,
// read after the process was let go and its send forgotten, and read after both. Each time the
// lane holds one refusal of the delivery and the prompt reads as not delivered.
func TestARefusalReadDuringItsSendIsRecordedByItsDelivery(t *testing.T) {
	type step int
	const (
		refuse step = iota
		letGo
	)
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"the refusal, then the send returns", []step{refuse}},
		{"the refusal, then the process is let go", []step{refuse, letGo}},
		{"the process is let go, then the refusal", []step{letGo, refuse}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			events := workerFacts(h)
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
			for _, s := range tc.steps {
				var ev Event = StreamLateRefusal{Claim: h.token, DeliveryID: refused, Error: "agent busy",
					Outcome: runtime.OutcomeAgentBusy, ConnSequence: gated.Sequence()}
				if s == letGo {
					ev = RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
				}
				if err := h.m.Handle(h.ctx, ev); err != nil {
					t.Fatal(err)
				}
			}
			gated.release <- struct{}{}
			h.m.Wait()
			got := events()
			facts := factsOf(got, refused)
			if slices.Index(facts, "prompt_refused:agent_busy") < 0 || !slices.Contains(facts, "prompt_result:sent") {
				t.Fatalf("facts of the refused prompt = %v, want its sent result and its refusal", facts)
			}
			if n := len(slices.DeleteFunc(slices.Clone(facts), func(f string) bool { return !strings.HasPrefix(f, "prompt_refused:") })); n != 1 {
				t.Fatalf("refusals of the prompt = %d (%v), want one", n, facts)
			}
			if delivered(got, refused) {
				t.Fatalf("the refused prompt reads as delivered: %v", facts)
			}
		})
	}
}

// A late refusal of an earlier prompt of the task, still outstanding after the wait for its turn
// ran out and the task went again under a new id, is recorded by that earlier prompt's delivery:
// the earlier prompt reads as not delivered, and the later one, which nothing refused, as sent.
func TestALateRefusalOfAnEarlierOutstandingPromptIsRecordedByItsDelivery(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.conn.SetStreaming(true)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0].DeliveryID
	h.advance(testRPC)
	h.observe(runtime.Alive)
	later := h.wantPrompts(2)[1].DeliveryID
	if later == first || !slices.Contains(h.outstanding(), first) {
		t.Fatalf("outstanding after the resend = %v, want the earlier prompt %s beside the later %s", h.outstanding(), first, later)
	}
	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: first, Error: busyWords, Outcome: runtime.OutcomeAgentBusy,
		ConnSequence: h.conn.Sequence()})
	h.m.Wait()
	got := events()
	if !slices.Contains(factsOf(got, first), "prompt_refused:agent_busy") || delivered(got, first) {
		t.Fatalf("facts of the earlier prompt = %v, want its refusal recorded", factsOf(got, first))
	}
	if !delivered(got, later) {
		t.Fatalf("facts of the later prompt = %v, want it read as delivered", factsOf(got, later))
	}
}

// The worker answers every request of a delivery it ran once, and a refusal can reach the daemon
// live and again replayed on a later connection: the lane records one refusal of the delivery.
func TestARefusalReadTwiceIsRecordedOnce(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0].DeliveryID
	h.m.Wait()
	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: sent, Error: "agent busy", Outcome: runtime.OutcomeAgentBusy, ConnSequence: h.conn.Sequence()})
	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: sent, Error: "agent busy", Outcome: runtime.OutcomeAgentBusy,
		Replayed: true, ConnSequence: h.conn.Sequence() + 1})
	h.m.Wait()
	if facts, want := factsOf(events(), sent), []string{"prompt:operator task", "prompt_result:sent", "prompt_refused:agent_busy"}; !slices.Equal(facts, want) {
		t.Fatalf("facts of the prompt = %v, want %v", facts, want)
	}
}

// A refusal whose answer carries no machine-readable code (OutcomeUnrecognised, which is "") still
// names a reason, as the lane's contract requires of every refusal.
func TestARefusalWithNoCodeNamesItUnrecognised(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0].DeliveryID
	h.m.Wait()
	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: sent, Error: "the worker refused this prompt", ConnSequence: h.conn.Sequence()})
	h.m.Wait()
	if facts := factsOf(events(), sent); !slices.Contains(facts, "prompt_refused:unrecognised") {
		t.Fatalf("facts of the prompt = %v, want its refusal named unrecognised", facts)
	}
}

// The lane is published in the order its rows commit, so a prompt's result whose write stalled can
// land after a later prompt's events: the process the first prompt went to was let go while that
// write waited, its refusal moved the task to a delivery of its own, and that delivery went to the
// relaunched process. Paired by delivery, the lane still says which prompt was delivered: the
// later one, though the earlier one's sent result is the last fact the lane holds.
func TestAStalledResultCommittedAfterALaterPromptStillPairsByDelivery(t *testing.T) {
	h := newBareHarness(t)
	var mu sync.Mutex
	var events []WorkerEvent
	first, stall, stalled := "", make(chan struct{}), make(chan string, 1)
	h.deps.WorkerEvent = func(_ context.Context, event WorkerEvent) error {
		mu.Lock()
		if first == "" && event.Kind == WorkerEventPrompt {
			first = event.Delivery
		}
		held := event.Kind == WorkerEventPromptResult && event.Delivery == first &&
			!slices.ContainsFunc(events, func(e WorkerEvent) bool { return e.Kind == WorkerEventPromptResult && e.Delivery == first })
		mu.Unlock()
		if held {
			stalled <- event.Delivery
			<-stall
		}
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
		return nil
	}
	recorded := func() []WorkerEvent {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(events)
	}
	handle := func(ev Event) {
		t.Helper()
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	until := func(what string, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("waited 10s for %s; events %+v", what, recorded())
			}
		}
	}
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	handle(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	earlier := waitFor(t, "the stalled result", stalled)
	handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	handle(StreamLateRefusal{Claim: h.token, DeliveryID: earlier, Error: "agent busy", Outcome: runtime.OutcomeAgentBusy,
		ConnSequence: h.conn.Sequence()})
	handle(RequestResume{Claim: h.token, By: SuspendedByOperator})
	until("the relaunch to record its process", func() bool { c := h.m.Claim(); return c.State == StateLaunching && c.Locator != nil })
	h.conns.Register(h.token, h.conn)
	handle(StreamHello{Claim: h.token, Generation: h.generation()})
	handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
	handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
	later := ""
	until("the later prompt's result", func() bool {
		for _, e := range recorded() {
			if e.Kind == WorkerEventPromptResult && e.Delivery != earlier {
				later = e.Delivery
			}
		}
		return later != ""
	})
	close(stall)
	h.m.Wait()
	got := recorded()
	at := func(delivery string) int {
		return slices.IndexFunc(got, func(e WorkerEvent) bool { return e.Kind == WorkerEventPromptResult && e.Delivery == delivery })
	}
	if at(earlier) < at(later) {
		t.Fatalf("the earlier result landed at %d, before the later one at %d: the stall did not reorder the lane; events %+v", at(earlier), at(later), got)
	}
	if facts := factsOf(got, later); len(facts) != 2 || !strings.HasPrefix(facts[0], "prompt:") || facts[1] != "prompt_result:sent" || !delivered(got, later) {
		t.Fatalf("facts of the later delivery %s = %v, want its own prompt and its sent result, read as delivered", later, facts)
	}
	if facts := factsOf(got, earlier); !slices.Contains(facts, "prompt_refused:agent_busy") || facts[len(facts)-1] != "prompt_result:sent" || delivered(got, earlier) {
		t.Fatalf("facts of the earlier delivery %s = %v, want its refusal and its stalled sent result last, read as not delivered", earlier, facts)
	}
}

// Every worker-event write runs under the bound of a decision's store call (Machine.bounded), the
// refusal's under the machine's lock among them, so a database that stopped answering holds
// neither the lock nor a send for the length of the outage.
func TestEveryWorkerEventWriteIsBounded(t *testing.T) {
	h := newBareHarness(t)
	if _, set := h.ctx.Deadline(); set {
		t.Fatal("the harness context has a deadline of its own, so a bounded write cannot be told from one")
	}
	var mu sync.Mutex
	bounded := map[string]bool{}
	h.deps.WorkerEvent = func(ctx context.Context, event WorkerEvent) error {
		mu.Lock()
		defer mu.Unlock()
		_, set := ctx.Deadline()
		bounded[event.Kind] = set
		return nil
	}
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0].DeliveryID
	h.m.Wait()
	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: sent, Error: "agent busy", Outcome: runtime.OutcomeAgentBusy, ConnSequence: h.conn.Sequence()})
	h.m.Wait()
	mu.Lock()
	defer mu.Unlock()
	if want := map[string]bool{"prompt": true, "prompt_result": true, "prompt_refused": true}; !maps.Equal(bounded, want) {
		t.Fatalf("worker-event writes with a deadline = %v, want %v", bounded, want)
	}
}

// A prompt the lane cannot record is not sent, and its failure is the store's: logged under its
// own name, uncharged, and never as the transport losing the prompt.
func TestAPromptTheLaneCannotRecordIsNotSentAndIsTheStores(t *testing.T) {
	h := newBareHarness(t)
	h.deps.WorkerEvent = func(_ context.Context, event WorkerEvent) error {
		if event.Kind == WorkerEventPrompt {
			return errors.New("the store is down")
		}
		return nil
	}
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	h.m.Wait()
	if sent := h.prompts(); len(sent) != 0 {
		t.Fatalf("prompts sent = %+v, want none: the lane did not hold the prompt", sent)
	}
	if lines := h.logs.lines("could not record the prompt on the worker lane"); len(lines) != 1 {
		t.Fatalf("log lines naming the worker lane's store = %v, want one; log:\n%s", lines, h.logs.String())
	}
	if lines := h.logs.lines("lost to the transport"); len(lines) != 0 {
		t.Fatalf("the failed record was logged as the transport's: %v", lines)
	}
	h.wantBudgets(Budgets{})
}
