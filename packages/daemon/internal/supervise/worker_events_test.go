package supervise

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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

// workerFacts collects every worker event queued by a machine built from h.deps after the call; a
// test whose machine is built already copies the hook to it (h.m.deps.WorkerEvent).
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

// A role an issue's plan defines (runtime.SpawnSpec.PlanRole) runs the model that definition gives
// it, and the launch keeps that selector for the lane's launch event (the store's
// queueClaimWorker reads Claim.SessionRun.WorkerModel); its prompts name the plan role and a
// reason, as every prompt does.
func TestAPlanDefinedRolesLaunchKeepsItsModelAndItsPromptsNameAReason(t *testing.T) {
	const planned claim.Role = "code-checker"
	h := newBareHarness(t)
	events := workerFacts(h)
	h.token = claim.Token("legion-legion-legion-209-" + planned)
	h.specs.runsPlanRole("claude-opus-4-5")
	c := queuedClaim()
	c.Token, c.Role = h.token, planned
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	if run := h.claim().SessionRun; run.WorkerModel != "claude-opus-4-5" || run.WorkerRelease != h.deps.WorkerRelease {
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
func factsOf(events []WorkerEvent, send string) []string {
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
func sendReading(events []WorkerEvent, send string) string {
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
func delivered(events []WorkerEvent, send string) bool {
	return sendReading(events, send) == readDelivered
}

// unknown is whether the contract reads send as unknown, a send nothing says ran or did not
// (sendReading); it is false for a send the lane holds no fact of.
func unknown(events []WorkerEvent, send string) bool {
	return len(factsOf(events, send)) > 0 && sendReading(events, send) == readUnknown
}

// sendRefusal is a late refusal of the recorded send p, arriving live on the connection numbered seq.
func sendRefusal(h *harness, p fake.Prompt, outcome runtime.Outcome, seq uint64) StreamLateRefusal {
	return StreamLateRefusal{Claim: h.token, DeliveryID: p.DeliveryID, SendID: p.SendID, Error: "agent busy",
		Outcome: outcome, ConnSequence: seq}
}

// A worker that acknowledges a prompt and then refuses it (Oh My Pi's refusal after the
// acknowledgement, the Claude Code bridge's busy answer) leaves a send whose result read sent: the
// lane records the refusal under that send, so it reads as not delivered, and the task sent again
// goes under a send of its own, which reads as delivered.
func TestAPromptRefusedAfterItsAcknowledgementIsRecordedUnderItsSend(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	refused := h.wantPrompts(1)[0]
	h.m.Wait()
	h.conn.SetStreaming(false)
	h.must(sendRefusal(h, refused, runtime.OutcomePromptRefused, h.conn.Sequence()))
	h.advance(testRPC)
	h.observe(runtime.Alive)
	resent := h.wantPrompts(2)[1]
	h.m.Wait()
	got := events()
	if want := []string{"prompt:operator task", "prompt_result:sent", "prompt_refused:prompt_refused"}; !slices.Equal(factsOf(got, refused.SendID), want) {
		t.Fatalf("facts of the refused send = %v, want %v; all events %+v", factsOf(got, refused.SendID), want, got)
	}
	if want := []string{"prompt:retry of operator task", "prompt_result:sent"}; resent.SendID == refused.SendID || !slices.Equal(factsOf(got, resent.SendID), want) {
		t.Fatalf("facts of the send of the task again (%s) = %v, want %v", resent.SendID, factsOf(got, resent.SendID), want)
	}
	if r := sendReading(got, refused.SendID); r != readNotDelivered || !delivered(got, resent.SendID) {
		t.Fatalf("the refused send, its sent result before its refusal, reads %q, and the send again delivered %t; want %q and true",
			r, delivered(got, resent.SendID), readNotDelivered)
	}
}

// A refusal of a send still in flight is recorded under that send however it falls against the
// process's end, each read before the send returns: with the process running, before the process
// is let go, and after the process was let go and its send forgotten. Each time the lane holds one
// refusal of the send and it reads as not delivered.
func TestARefusalReadDuringItsSendIsRecordedUnderItsSend(t *testing.T) {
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
			waitFor(t, "the blocked prompt", gated.entered)
			send := gated.lastSend()
			gated.SetStreaming(false)
			for _, s := range tc.steps {
				var ev Event = StreamLateRefusal{Claim: h.token, DeliveryID: send.Delivery, SendID: send.ID, Error: "agent busy",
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
			facts := factsOf(got, send.ID)
			if !slices.Contains(facts, "prompt_refused:agent_busy") || !slices.Contains(facts, "prompt_result:sent") {
				t.Fatalf("facts of the refused send = %v, want its sent result and its refusal", facts)
			}
			if n := len(slices.DeleteFunc(slices.Clone(facts), func(f string) bool { return !strings.HasPrefix(f, "prompt_refused:") })); n != 1 {
				t.Fatalf("refusals of the send = %d (%v), want one", n, facts)
			}
			if r := sendReading(got, send.ID); r != readNotDelivered {
				t.Fatalf("the refused send reads %q, want %q whatever the order of its facts: %v", r, readNotDelivered, facts)
			}
		})
	}
}

// A late refusal of an earlier send of the task, still outstanding after the wait for its turn ran
// out and the task went again under a new delivery, is recorded under that earlier send: it reads
// as not delivered, and the later send, which nothing refused, as delivered.
func TestALateRefusalOfAnEarlierOutstandingPromptIsRecordedUnderItsSend(t *testing.T) {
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
	first := h.wantPrompts(1)[0]
	h.advance(testRPC)
	h.observe(runtime.Alive)
	later := h.wantPrompts(2)[1]
	if later.DeliveryID == first.DeliveryID || !slices.Contains(h.outstanding(), first.DeliveryID) {
		t.Fatalf("outstanding after the resend = %v, want the earlier prompt %s beside the later %s", h.outstanding(), first.DeliveryID, later.DeliveryID)
	}
	h.must(sendRefusal(h, first, runtime.OutcomeAgentBusy, h.conn.Sequence()))
	h.m.Wait()
	got := events()
	if !slices.Contains(factsOf(got, first.SendID), "prompt_refused:agent_busy") || delivered(got, first.SendID) {
		t.Fatalf("facts of the earlier send = %v, want its refusal recorded", factsOf(got, first.SendID))
	}
	if !delivered(got, later.SendID) {
		t.Fatalf("facts of the later send = %v, want it read as delivered", factsOf(got, later.SendID))
	}
}

// One send's refusal can reach the daemon live and again replayed on a later connection: the lane
// records one refusal of the send.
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
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	h.must(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()))
	replayed := sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()+1)
	replayed.Unawaited = true
	h.must(replayed)
	h.m.Wait()
	if facts, want := factsOf(events(), sent.SendID), []string{"prompt:operator task", "prompt_result:sent", "prompt_refused:agent_busy"}; !slices.Equal(facts, want) {
		t.Fatalf("facts of the send = %v, want %v", facts, want)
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
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	h.must(sendRefusal(h, sent, runtime.OutcomeUnrecognised, h.conn.Sequence()))
	h.m.Wait()
	if facts := factsOf(events(), sent.SendID); !slices.Contains(facts, "prompt_refused:unrecognised") {
		t.Fatalf("facts of the send = %v, want its refusal named unrecognised", facts)
	}
}

// The steps of TestAReplayedRefusalOnlyClearsTheMarkItsPromptSet, read on the worker lane. A restart
// re-sends the delivery the earlier daemon's send was acknowledged under, and the shim replays Oh
// My Pi's refusal of that earlier send while the re-send is in flight. The refusal names the
// earlier send, so the re-send, which the worker acknowledged, reads as delivered.
func TestAReplayedRefusalOfAnEarlierSendLeavesTheReSendDelivered(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0]

	h.restart()
	gated := newGatedConn()
	h.conns.Register(h.token, gated)
	if err := h.m.Handle(h.ctx, StreamHello{Claim: h.token, Generation: h.generation()}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the re-send", gated.entered)
	resend := gated.lastSend()
	if resend.Delivery != first.DeliveryID {
		t.Fatalf("the restart re-sent %s, want %s: this test proves nothing", resend.Delivery, first.DeliveryID)
	}
	replayed := sendRefusal(h, first, runtime.OutcomeAgentBusy, gated.Sequence())
	replayed.Unawaited = true
	if err := h.m.Handle(h.ctx, replayed); err != nil {
		t.Fatal(err)
	}
	gated.release <- struct{}{}
	h.m.Wait()
	got := events()
	if !delivered(got, resend.ID) {
		t.Fatalf("facts of the re-send = %v, want it read as delivered: the replayed refusal answered the earlier send", factsOf(got, resend.ID))
	}
	// The restart left this machine no record of the earlier send, so its refusal is that send's
	// result (recordPromptRefused).
	if facts := factsOf(got, first.SendID); !slices.Contains(facts, "prompt_result:refused") || sendReading(got, first.SendID) != readNotDelivered {
		t.Fatalf("facts of the earlier send = %v, read %q; want its refusal recorded and the send read %q",
			facts, sendReading(got, first.SendID), readNotDelivered)
	}
}

// The steps of TestAReplayedCopyOfAnAnsweredRefusalChargesNothing, read on the worker lane. A send
// lost in transit is sent again, and Oh My Pi refuses the delivery outright; the shim answers the
// re-send and replays the same answer for the lost send. Neither send was accepted, so the lane
// records no prompt_refused: the lost send's result is the transport's error, and the re-send's is
// refused.
func TestAReplayedCopyOfAnOutrightRefusalRecordsNoRefusal(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.conn.FailPrompt(errBoom)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0]
	h.conn.RefusePrompt("the model provider refused the request")
	h.observe(runtime.Alive)
	if second := h.wantPrompts(2)[1]; second.DeliveryID != first.DeliveryID {
		t.Fatalf("the re-send went under %s, want the lost send's %s: this test proves nothing", second.DeliveryID, first.DeliveryID)
	}
	replayed := sendRefusal(h, first, runtime.OutcomeUnrecognised, h.conn.Sequence())
	replayed.Unawaited = true
	h.must(replayed)
	h.m.Wait()
	for _, event := range events() {
		if event.Kind == WorkerEventPromptRefused {
			t.Fatalf("the lane recorded %+v, want no prompt_refused: neither send was accepted", event)
		}
	}
}

// The steps of TestAReplayedRefusalLeavesTheReSendUnderItsIdUnanswered, read on the worker lane,
// with the replayed refusal of the earlier daemon's send read before and after the re-send's
// acknowledgement: in both orders the refusal names the earlier send, and the re-send reads as
// delivered.
func TestAReplayedRefusalLeavesTheReSendDeliveredInEitherOrder(t *testing.T) {
	for _, refusalFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("refusal before the acknowledgement %t", refusalFirst), func(t *testing.T) {
			h := newBareHarness(t)
			events := workerFacts(h)
			c := queuedClaim()
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
			first := h.wantPrompts(1)[0]
			h.restart()
			gated := newGatedConn()
			h.conns.Register(h.token, gated)
			if err := h.m.Handle(h.ctx, StreamHello{Claim: h.token, Generation: h.generation()}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the re-send", gated.entered)
			resend := gated.lastSend()
			if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
				t.Fatal(err)
			}
			replayed := sendRefusal(h, first, runtime.OutcomeAgentBusy, gated.Sequence())
			replayed.Unawaited = true
			if refusalFirst {
				if err := h.m.Handle(h.ctx, replayed); err != nil {
					t.Fatal(err)
				}
			}
			gated.release <- struct{}{}
			h.m.Wait()
			if !refusalFirst {
				h.must(replayed)
			}
			h.m.Wait()
			got := events()
			if r := sendReading(got, first.SendID); !delivered(got, resend.ID) || r != readNotDelivered {
				t.Fatalf("the re-send delivered %t (%v); the earlier send, holding a sent result and a refusal, reads %q (%v); want true and %q",
					delivered(got, resend.ID), factsOf(got, resend.ID), r, factsOf(got, first.SendID), readNotDelivered)
			}
		})
	}
}

// The lane holds a row back only behind an earlier row it can read, and a write that has not
// committed is not one, so a send's result whose write stalled can land after a later send's
// events: the process the first send went to was let go while that write waited, its refusal moved
// the task to a delivery of its own, and that delivery went to the
// relaunched process. Paired by send, the lane still says which send was delivered: the later one,
// though the earlier one's sent result is the last fact the lane holds.
func TestAStalledResultCommittedAfterALaterPromptStillPairsBySend(t *testing.T) {
	h := newBareHarness(t)
	var mu sync.Mutex
	var events []WorkerEvent
	first, stall, stalled := "", make(chan struct{}), make(chan string, 1)
	h.deps.WorkerEvent = func(_ context.Context, event WorkerEvent) error {
		mu.Lock()
		if first == "" && event.Kind == WorkerEventPrompt {
			first = event.Send
		}
		held := event.Kind == WorkerEventPromptResult && event.Send == first &&
			!slices.ContainsFunc(events, func(e WorkerEvent) bool { return e.Kind == WorkerEventPromptResult && e.Send == first })
		mu.Unlock()
		if held {
			stalled <- event.Send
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
	handle(StreamLateRefusal{Claim: h.token, DeliveryID: runtime.SendDelivery(earlier), SendID: earlier, Error: "agent busy",
		Outcome: runtime.OutcomeAgentBusy, ConnSequence: h.conn.Sequence()})
	handle(RequestResume{Claim: h.token, By: SuspendedByOperator})
	until("the relaunch to record its process", func() bool { c := h.m.Claim(); return c.State == StateLaunching && c.Locator != nil })
	h.conns.Register(h.token, h.conn)
	handle(StreamHello{Claim: h.token, Generation: h.generation()})
	handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
	handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
	later := ""
	until("the later send's result", func() bool {
		for _, e := range recorded() {
			if e.Kind == WorkerEventPromptResult && e.Send != earlier {
				later = e.Send
			}
		}
		return later != ""
	})
	close(stall)
	h.m.Wait()
	got := recorded()
	at := func(send string) int {
		return slices.IndexFunc(got, func(e WorkerEvent) bool { return e.Kind == WorkerEventPromptResult && e.Send == send })
	}
	if at(earlier) < at(later) {
		t.Fatalf("the earlier result landed at %d, before the later one at %d: the stall did not reorder the lane; events %+v", at(earlier), at(later), got)
	}
	if facts := factsOf(got, later); len(facts) != 2 || !strings.HasPrefix(facts[0], "prompt:") || facts[1] != "prompt_result:sent" || !delivered(got, later) {
		t.Fatalf("facts of the later send %s = %v, want its own prompt and its sent result, read as delivered", later, facts)
	}
	if facts := factsOf(got, earlier); !slices.Contains(facts, "prompt_refused:agent_busy") || facts[len(facts)-1] != "prompt_result:sent" ||
		sendReading(got, earlier) != readNotDelivered {
		t.Fatalf("facts of the earlier send %s = %v, want its refusal and its stalled sent result last, read as %q", earlier, facts, readNotDelivered)
	}
}

// Acceptance's case: a send whose wait ran out, whose frame the worker then ran. Its result reads
// timeout. The worker's result of the turn the daemon never matched to a prompt names that send and
// says its agent ran a turn (StreamPromptResult.AgentInvoked), so the lane records prompt_confirmed
// under that send, which reads as delivered; the same result confirms the task.
func TestASendWhoseWaitRanOutAndWasTakenReadsDelivered(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.conn.FailPrompt(fmt.Errorf("%w: %w", runtime.ErrPromptUnanswered, runtime.ErrNoAnswer))
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	if got := events(); !unknown(got, sent.SendID) || delivered(got, sent.SendID) {
		t.Fatalf("facts of the send after its wait ran out = %v, want it read as unknown", factsOf(got, sent.SendID))
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
	h.m.Wait()
	got := events()
	if p := h.pending(); p.ConfirmedAt.IsZero() && !p.Ran {
		t.Fatalf("pending after the result = %+v, want the machine to have taken the delivery as run: this test proves nothing", p)
	}
	want := []string{"prompt:implementer start", "prompt_result:timeout", "prompt_confirmed:"}
	if facts := factsOf(got, sent.SendID); !slices.Equal(facts, want) {
		t.Fatalf("facts of the send = %v, want %v", facts, want)
	}
	if !delivered(got, sent.SendID) || unknown(got, sent.SendID) {
		t.Fatalf("the send the worker ran reads delivered %t unknown %t, want true and false", delivered(got, sent.SendID), unknown(got, sent.SendID))
	}
}

// A send whose wait ran out and which nothing confirms reads as unknown: the frame was written, so
// the worker may run it yet, and the lane says neither that it ran nor that it did not.
func TestASendWhoseWaitRanOutAndIsNeverConfirmedReadsUnknown(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.conn.FailPrompt(fmt.Errorf("%w: %w", runtime.ErrPromptUnanswered, runtime.ErrNoAnswer))
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	h.conn.FailPrompt(nil)
	h.observe(runtime.Alive)
	later := h.wantPrompts(2)[1]
	h.m.Wait()
	got := events()
	if want := []string{"prompt:implementer start", "prompt_result:timeout"}; !slices.Equal(factsOf(got, sent.SendID), want) {
		t.Fatalf("facts of the send whose wait ran out = %v, want %v", factsOf(got, sent.SendID), want)
	}
	if !unknown(got, sent.SendID) || delivered(got, sent.SendID) {
		t.Fatalf("the send reads unknown %t delivered %t, want true and false", unknown(got, sent.SendID), delivered(got, sent.SendID))
	}
	if later.SendID == sent.SendID || !delivered(got, later.SendID) {
		t.Fatalf("facts of the send after it (%s) = %v, want its own sent result", later.SendID, factsOf(got, later.SendID))
	}
}

// Two sends of one delivery both time out, and the shim (the real shimwire.Dedupe) forwarded only
// the first: it holds every later send of a delivery while the first is unanswered. The worker runs
// the first, and its result names that send's request id, so the lane confirms exactly that send:
// the first reads delivered, and the second stays unknown because its own wait also timed out.
func TestAConfirmationNamesTheSendTheShimForwardedNotTheNewest(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.conn.FailPrompt(fmt.Errorf("%w: %w", runtime.ErrPromptUnanswered, runtime.ErrNoAnswer))
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0]
	h.m.Wait()
	h.observe(runtime.Alive)
	second := h.wantPrompts(2)[1]
	h.m.Wait()
	if second.DeliveryID != first.DeliveryID || second.SendID == first.SendID {
		t.Fatalf("UNKNOWN: the second send %+v is not a new send of %s, so the shim has no send to hold", second, first.DeliveryID)
	}
	var shim shimwire.Dedupe
	var forwarded []string
	for _, p := range h.prompts() {
		if forward, replies := shim.DaemonFrame(shimwire.Prompt{ID: p.SendID, DeliveryID: p.DeliveryID, Message: p.Message}); forward {
			forwarded = append(forwarded, p.SendID)
		} else if len(replies) != 0 {
			t.Fatalf("UNKNOWN: the shim answered the held send %s itself with %+v", p.SendID, replies)
		}
	}
	if !slices.Equal(forwarded, []string{first.SendID}) {
		t.Fatalf("UNKNOWN: the shim forwarded %v, want the first send %s alone", forwarded, first.SendID)
	}
	fanout := shim.AgentFrame(shimwire.Response{ID: first.SendID, Command: shimwire.TypePrompt, Success: true})
	if len(fanout) != 1 || fanout[0].(shimwire.Response).ID != second.SendID {
		t.Fatalf("UNKNOWN: the worker's acknowledgement fanned out to %+v, want the held send %s", fanout, second.SendID)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: first.DeliveryID, SendID: first.SendID, AgentInvoked: true,
		Status: shimwire.PromptStatusCompleted})
	h.m.Wait()
	if p := h.pending(); p.ConfirmedAt.IsZero() && !p.Ran {
		t.Fatalf("UNKNOWN: pending after the result = %+v, the machine did not take the delivery as run", p)
	}
	got := events()
	if facts, want := factsOf(got, first.SendID), []string{"prompt:implementer start", "prompt_result:timeout", "prompt_confirmed:"}; !slices.Equal(facts, want) {
		t.Fatalf("facts of the send the worker ran = %v, want %v", facts, want)
	}
	if r := sendReading(got, second.SendID); r != readUnknown || slices.Contains(factsOf(got, second.SendID), "prompt_confirmed:") {
		t.Fatalf("the send the shim held reads %q with facts %v, want %q and no confirmation", r, factsOf(got, second.SendID), readUnknown)
	}
	if r := sendReading(got, first.SendID); r != readDelivered {
		t.Fatalf("the send the worker ran reads %q, want %q", r, readDelivered)
	}
}

// A send whose wait ran out under an earlier daemon is confirmed by the daemon after the restart
// that reads the worker's result of it: this machine holds no record of the send, and the result's
// request id names it, so the earlier send reads delivered.
func TestAConfirmationAfterARestartNamesTheEarlierDaemonsSend(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.conn.FailPrompt(fmt.Errorf("%w: %w", runtime.ErrPromptUnanswered, runtime.ErrNoAnswer))
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0]
	h.m.Wait()
	h.restart()
	h.m.deps.WorkerEvent = h.deps.WorkerEvent
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: first.DeliveryID, SendID: first.SendID,
		AgentInvoked: true, Status: shimwire.PromptStatusCompleted}); err != nil {
		t.Fatal(err)
	}
	h.m.Wait()
	if p := h.pending(); p.ConfirmedAt.IsZero() && !p.Ran {
		t.Fatalf("UNKNOWN: pending after the result = %+v, the restarted machine did not take the delivery as run", p)
	}
	got := events()
	if facts, want := factsOf(got, first.SendID), []string{"prompt:implementer start", "prompt_result:timeout", "prompt_confirmed:"}; !slices.Equal(facts, want) {
		t.Fatalf("facts of the earlier daemon's send = %v, want %v", facts, want)
	}
	if r := sendReading(got, first.SendID); r != readDelivered {
		t.Fatalf("the earlier daemon's send the worker ran reads %q, want %q", r, readDelivered)
	}
}

// A worker event whose write the daemon's own stop cut short (cutByStop) is logged at Info: the
// stop cancelled the machine's context, and the database refused nothing. A write that ran out its
// bound while the daemon stops waited on the database, and a cancellation the stop did not make is
// no stop's, so both stay at Error, as every other failed write does (writeWorkerEvent). The write
// here is the confirmation of an earlier daemon's send, which a result that ran a turn records
// first; the stop, where there is one, comes while the write runs.
func TestALaneWriteTheDaemonsStopCutShortIsLoggedAtInfo(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stopping bool
		err      error
		want     slog.Level
	}{
		{name: "cancelled by the stop", stopping: true, err: context.Canceled, want: slog.LevelInfo},
		{name: "out of its bound while the daemon stops", stopping: true, err: context.DeadlineExceeded, want: slog.LevelError},
		{name: "cancelled while the daemon runs", err: context.Canceled, want: slog.LevelError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.m.Wait()
			h.m.deps.WorkerEvent = func(context.Context, WorkerEvent) error {
				if tc.stopping {
					h.shutdown()
				}
				return fmt.Errorf("queue the worker event: %w", tc.err)
			}

			_ = h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: "delivery-1",
				SendID: "delivery-1.EARLIERDAEMON", AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
			h.m.Wait()

			lines := h.records.of(workerEventWriteLine)
			if len(lines) != 1 {
				t.Fatalf("the failed lane write is logged %d times, want once", len(lines))
			}
			if kind, _ := lines[0].attr("kind"); kind.String() != string(WorkerEventPromptConfirmed) {
				t.Fatalf("the failed lane write is of kind %s, want %s", kind, WorkerEventPromptConfirmed)
			}
			if lines[0].level != tc.want {
				t.Fatalf("the failed lane write is logged at %s, want %s", lines[0].level, tc.want)
			}
		})
	}
}

// A send whose wait ran out was never answered, so a refusal of it is its answer, whether the shim
// replays it on a later connection or the connection that sent the send passes it on after that
// wait ended (StreamLateRefusal.Unawaited): it is recorded under the send, which reads not
// delivered. The rows differ only in the connection the refusal arrived on (ConnSequence), which
// the record does not read, so both reach the same code; the stream's passing on of a refusal on
// the connection that sent the send is tested end to end in
// TestARefusalOnTheConnectionOfASendWhoseWaitRanOutIsRecorded.
func TestAnUnawaitedRefusalOfASendWhoseWaitRanOutIsRecorded(t *testing.T) {
	for _, tc := range []struct {
		name string
		// later is how many connections after the send's own the refusal arrives on.
		later uint64
	}{
		{name: "on the connection that sent it"},
		{name: "replayed on a later connection", later: 1},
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
			h.conn.FailPrompt(fmt.Errorf("%w: %w", runtime.ErrPromptUnanswered, runtime.ErrNoAnswer))
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
			sent := h.wantPrompts(1)[0]
			h.m.Wait()
			refusal := sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()+tc.later)
			refusal.Unawaited = true
			h.must(refusal)
			h.m.Wait()
			got := events()
			if facts, want := factsOf(got, sent.SendID), []string{"prompt:implementer start", "prompt_result:timeout", "prompt_refused:agent_busy"}; !slices.Equal(facts, want) {
				t.Fatalf("facts of the send whose wait ran out = %v, want %v", facts, want)
			}
			if r := sendReading(got, sent.SendID); r != readNotDelivered {
				t.Fatalf("the send reads %q, want %q", r, readNotDelivered)
			}
		})
	}
}

// A result that ran no turn (the agent was busy) says the worker did not take the send, so it
// confirms nothing: the send whose wait ran out stays unknown.
func TestAResultThatRanNoTurnConfirmsNothing(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.conn.FailPrompt(fmt.Errorf("%w: %w", runtime.ErrPromptUnanswered, runtime.ErrNoAnswer))
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	_ = h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
		Error: busyWords, Code: shimwire.CodeSessionBusy, Outcome: runtime.OutcomeAgentBusy})
	h.m.Wait()
	got := events()
	if facts := factsOf(got, sent.SendID); slices.Contains(facts, "prompt_confirmed:") || !unknown(got, sent.SendID) {
		t.Fatalf("facts of the send = %v, read %q; want no confirmation and %q", facts, sendReading(got, sent.SendID), readUnknown)
	}
}

// A refusal of a send this machine never made, an earlier daemon's whose prompt that daemon
// recorded on this lane, is that send's result, `refused`: this machine never saw the worker
// accept it, so it cannot say the worker took it first.
func TestARefusalOfASendThisDaemonNeverMadeIsItsResult(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	earlier := fake.Prompt{DeliveryID: sent.DeliveryID, SendID: sent.DeliveryID + runtime.SendSeparator + "ANEARLIERDAEMONSSEND"}
	replayed := sendRefusal(h, earlier, runtime.OutcomeUnrecognised, h.conn.Sequence())
	replayed.Unawaited = true
	h.must(replayed)
	h.m.Wait()
	got := events()
	if want := []string{"prompt_result:refused"}; !slices.Equal(factsOf(got, earlier.SendID), want) {
		t.Fatalf("facts of the earlier daemon's send = %v, want %v", factsOf(got, earlier.SendID), want)
	}
	if r := sendReading(got, earlier.SendID); r != readNotDelivered || !delivered(got, sent.SendID) {
		t.Fatalf("the earlier daemon's send reads %q, this machine's delivered %t; want %q and true",
			r, delivered(got, sent.SendID), readNotDelivered)
	}
}

// A refusal whose write the store refuses is recorded by the next refusal of that send: the send
// is marked refused only once its write lands.
func TestARefusalWhoseWriteFailsIsRecordedByTheNextOne(t *testing.T) {
	h := newBareHarness(t)
	var mu sync.Mutex
	var events []WorkerEvent
	failing := true
	h.deps.WorkerEvent = func(_ context.Context, event WorkerEvent) error {
		mu.Lock()
		defer mu.Unlock()
		if event.Kind == WorkerEventPromptRefused && failing {
			failing = false
			return errors.New("the store is down")
		}
		events = append(events, event)
		return nil
	}
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	h.must(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()))
	h.must(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()))
	h.m.Wait()
	mu.Lock()
	defer mu.Unlock()
	if facts := factsOf(events, sent.SendID); !slices.Contains(facts, "prompt_refused:agent_busy") {
		t.Fatalf("facts of the send = %v, want the refusal the second one recorded", facts)
	}
}

// recordedRefusal fails t unless the lane holds the agent's busy refusal of send (prompt_refused,
// agent_busy), whatever the decision that read it made of it.
func recordedRefusal(t *testing.T, events []WorkerEvent, send fake.Prompt) {
	t.Helper()
	if facts := factsOf(events, send.SendID); !slices.Contains(facts, "prompt_refused:agent_busy") {
		t.Fatalf("facts of the refused send = %v, want its refusal recorded although the decision ended before the fence", facts)
	}
}

// A late refusal is recorded under its send when the decision that reads it ends because the read
// a refused claim write owes has not landed (handle's awaitRead): the refusal is a fact of the
// worker whatever the machine makes of it.
func TestALateRefusalIsRecordedWhileAReadIsOwed(t *testing.T) {
	var events func() []WorkerEvent
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) { events = workerFacts(h) })
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	s.mu.Lock()
	s.readsFail = true
	s.mu.Unlock()
	s.refuseWhere(func(string, Claim) bool { return true })
	_ = h.handle(StreamTurnStart{Claim: h.token})
	h.m.mu.Lock()
	owed := h.m.rereadOwed
	h.m.mu.Unlock()
	if owed == "" {
		t.Fatal("no read is owed after the refused write: this test proves nothing")
	}
	_ = h.handle(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()))
	h.m.mu.Lock()
	owed = h.m.rereadOwed
	h.m.mu.Unlock()
	if owed == "" {
		t.Fatal("the read landed before the refusal was read, so its decision went on to the fence: this test proves nothing")
	}
	recordedRefusal(t, events(), sent)
}

// A late refusal is recorded under its send when the decision that reads it ends at a repair the
// store refuses: the claim write an earlier decision left owed.
func TestALateRefusalIsRecordedWhenItsRepairIsRefused(t *testing.T) {
	var events func() []WorkerEvent
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) { events = workerFacts(h) })
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	refusal := s.err
	s.mu.Lock()
	s.err = errors.New("the database closed the connection")
	s.mu.Unlock()
	s.refuseWhere(func(string, Claim) bool { return true })
	_ = h.handle(StreamTurnStart{Claim: h.token})
	h.m.mu.Lock()
	owes := h.m.owedWrite != nil
	h.m.mu.Unlock()
	if !owes {
		t.Fatal("no claim write is owed after the failed write: this test proves nothing")
	}
	s.mu.Lock()
	s.err = refusal
	s.mu.Unlock()
	if err := h.handle(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence())); !errors.Is(err, refusal) {
		t.Fatalf("the refusal's decision returned %v, want the store's refusal of its repair: this test proves nothing", err)
	}
	recordedRefusal(t, events(), sent)
}

// A late refusal is recorded under its send when the decision that reads it ends at a settle that
// fails: a suspended claim's unconfirmed production check task is put to the look fence, whose read
// fails.
func TestALateRefusalIsRecordedWhenItsSettleFails(t *testing.T) {
	h := newBareHarness(t)
	events := workerFacts(h)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, ID: "outbox:1", Row: 1, Task: "Production check of LEGION-209 (look 1).",
		Generation: 1, CheckLook: CheckLook{Look: 1, OpenedAt: h.clock.Now()}, LookID: "LOOKID00000000000000000001"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	if p := h.claim().Pending; p == nil || p.CheckLook.Look != 1 || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the suspension = %+v, want the look task unconfirmed: this test proves nothing", p)
	}
	failed := errors.New("the look fence could not be read")
	h.m.mu.Lock()
	h.m.deps.LookHolds = func(context.Context, string, CheckLook, string) (bool, error) { return false, failed }
	h.m.mu.Unlock()
	if err := h.handle(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence())); !errors.Is(err, failed) {
		t.Fatalf("the refusal's decision returned %v, want the settle's failed read: this test proves nothing", err)
	}
	recordedRefusal(t, events(), sent)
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
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	h.must(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()))
	h.m.Wait()
	mu.Lock()
	defer mu.Unlock()
	if want := map[string]bool{"prompt": true, "prompt_result": true, "prompt_refused": true}; !maps.Equal(bounded, want) {
		t.Fatalf("worker-event writes with a deadline = %v, want %v", bounded, want)
	}
}

// A prompt the lane cannot record is not sent, and its failure is the store's: logged under its
// own name (laneUnavailable), uncharged, and never as the transport losing the prompt. Where the
// daemon's own stop cut the lane's write short, its line says so, at Info, and names no store.
func TestAPromptTheLaneCannotRecordIsNotSentAndIsTheStores(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stopped bool
	}{
		{name: "the store is down"},
		{name: "the daemon's stop cuts the write short", stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.WorkerEvent = func(ctx context.Context, event WorkerEvent) error {
				if event.Kind != WorkerEventPrompt {
					return nil
				}
				if !tc.stopped {
					return errors.New("the store is down")
				}
				h.shutdown()
				return fmt.Errorf("queue the worker event: %w", ctx.Err())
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
			wantStoreFailureLine(t, h, laneUnavailable, slog.LevelWarn, tc.stopped)
			if lines := h.logs.lines("lost to the transport"); len(lines) != 0 {
				t.Fatalf("the failed record was logged as the transport's: %v", lines)
			}
			h.wantBudgets(Budgets{})
		})
	}
}
