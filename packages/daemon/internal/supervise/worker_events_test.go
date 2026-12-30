package supervise

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token})
	h.must(RequestSpawn{Claim: h.token, Exempt: true})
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

func TestPromptReasonNamesWhyEachTaskIsSent(t *testing.T) {
	implementing := Delivery{Phase: phase.Implementing}
	for _, tc := range []struct {
		name string
		d    Delivery
		role claim.Role
		want string
	}{
		{"a wake", Delivery{Reason: "wake checks: head1 failed build"}, claim.RoleImplementer, "wake checks"},
		{"a wake that names no detail", Delivery{Reason: "wake pause"}, claim.RoleImplementer, "wake pause"},
		{"a wake sent again", Delivery{Reason: "wake checks: head1: failed build", Prompted: true}, claim.RoleImplementer, "retry of wake checks"},
		{"a relaunch", Delivery{ID: relaunchTaskID()}, claim.RoleImplementer, "relaunch after process end"},
		{"a retro's wake", Delivery{ID: RetroWakeTaskID("outbox:7")}, claim.RoleArchitect, "retro finding"},
		{"a wait's time", Delivery{WaitID: "wait-3"}, claim.RoleImplementer, "wait due: wait-3"},
		{"a released pod's wake for a wait's time", Delivery{Reason: "wake wait_time: wait-3", WaitID: "wait-3"}, claim.RoleImplementer,
			"wake wait_time"},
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

func TestAWorkerEventNamesAWakeByItsKindAlone(t *testing.T) {
	t.Parallel()
	const marker = "typed-words"
	for _, kind := range []string{"delivery", "checks", "role_message", "agent_message", "followed_topic", "pause", "wait_time"} {
		reason := "wake " + kind + ": the detail: " + marker
		for _, tc := range []struct {
			name, want string
			send       func(*testing.T, *harness)
		}{
			{"a wake sent for the first time", "wake " + kind, func(t *testing.T, h *harness) {
				c := queuedClaim()
				if _, err := h.store.PutClaim(h.ctx, c); err != nil {
					t.Fatal(err)
				}
				h.start(c)
				h.reach(StateReady)
				h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: reason})
			}},
			{"a wake an earlier daemon stored and sent", "retry of wake " + kind, func(t *testing.T, h *harness) {
				restored := queuedClaim()
				restored.State, restored.Generation = StateReady, 3
				restored.Session, restored.SessionFile = session, sessionFile
				restored.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: h.token, Incarnation: "4242:77",
					Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
				restored.Pending = &Delivery{ID: "outbox:47", Task: "the task", Reason: reason, QueuedAt: epoch, Prompted: true}
				if _, err := h.store.PutClaim(h.ctx, restored); err != nil {
					t.Fatal(err)
				}
				if err := h.store.PutDelivery(h.ctx, h.token, *restored.Pending); err != nil {
					t.Fatalf("seed the stored wake: %v", err)
				}
				h.conns.Register(h.token, h.conn)
				h.start(restored)
				h.must(RequestReady{Claim: h.token, Generation: restored.Generation, Session: session})
			}},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				h := newBareHarness(t)
				var mu sync.Mutex
				var events []workerevent.Event
				h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
					mu.Lock()
					defer mu.Unlock()
					events = append(events, event)
					return nil
				}

				tc.send(t, h)

				mu.Lock()
				defer mu.Unlock()
				if len(events) != 2 || events[0].Kind != workerevent.Prompt || events[0].Reason != tc.want {
					t.Fatalf("worker events = %+v, want a prompt whose reason is %q and its result", events, tc.want)
				}
				if recorded := fmt.Sprintf("%+v", events); strings.Contains(recorded, marker) {
					t.Errorf("the worker events carry the wake's detail: %s", recorded)
				}
				if stored, ok := h.store.delivery(h.token); !ok || stored.Reason != reason {
					t.Errorf("the stored task = %+v (held %t), want its whole reason %q", stored, ok, reason)
				}
			})
		}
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
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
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
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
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

type storedResult struct {
	sent     fake.Prompt
	facts    []string
	attempts int
	joined   []string
	ids      []string
}

func storedResults(t *testing.T, failures int, failure error, joins bool) (storedResult, *harness) {
	t.Helper()
	h := newBareHarness(t)
	var mu sync.Mutex
	var stored []workerevent.Event
	var got storedResult
	h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
		mu.Lock()
		defer mu.Unlock()
		if event.Kind == workerevent.PromptResult {
			got.attempts++
			got.ids = append(got.ids, event.ID)
			if got.attempts <= failures {
				return failure
			}
		}
		stored = append(stored, event)
		return nil
	}
	if joins {
		h.deps.WorkerEventsWith = func(ctx context.Context, events []workerevent.Event, write func(context.Context) error) error {
			if err := write(ctx); err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			marked := h.store.load(h.token).Pending.MarkedBy
			for _, event := range events {
				got.ids = append(got.ids, event.ID)
				stored = append(stored, event)
				got.joined = append(got.joined, event.Kind+" with the delivery marked by "+marked)
			}
			return nil
		}
	}
	c := queuedClaim()
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task"})
	got.sent = h.wantPrompts(1)[0]
	h.m.Wait()
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	h.m.Wait()
	mu.Lock()
	defer mu.Unlock()
	got.facts = factsOf(stored, got.sent.SendID)
	return got, h
}

func TestAPromptResultTheStoreDidNotTakeIsStoredOnceItRecovers(t *testing.T) {
	outage := &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
	for _, tc := range []struct {
		name     string
		failures int
		joins    bool
		attempts int
		joined   int
	}{
		{name: "a result the store took is not written again", attempts: 1},
		{name: "one failed write is written again after the acknowledgement", failures: 1, attempts: 2},
		{name: "a write failed after the acknowledgement is written again after the turn's start", failures: 2, attempts: 3},
		{name: "one failed write is written in the acknowledgement's delivery write", failures: 1, joins: true, attempts: 1, joined: 1},
		{name: "a result the store took is not carried by a delivery write", joins: true, attempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := storedResults(t, tc.failures, outage, tc.joins)
			if want := []string{"prompt:implementer start", "prompt_result:sent"}; !slices.Equal(got.facts, want) {
				t.Fatalf("stored facts of the delivered send %s = %v after %d result writes, want %v", got.sent.SendID, got.facts, got.attempts, want)
			}
			if got.attempts != tc.attempts {
				t.Fatalf("result writes alone = %d, want %d: the store recovered after %d", got.attempts, tc.attempts, tc.failures)
			}
			want := slices.Repeat([]string{workerevent.PromptResult + " with the delivery marked by " + got.sent.SendID}, tc.joined)
			if !slices.Equal(got.joined, want) {
				t.Fatalf("results written with a delivery write = %v, want %v", got.joined, want)
			}
			if id := workerevent.PromptResult + ":" + got.sent.SendID; slices.ContainsFunc(got.ids, func(carried string) bool { return carried != id }) {
				t.Fatalf("the result's writes carried ids %v, want each to carry %s", got.ids, id)
			}
		})
	}
}

func TestAPromptResultTheStoreRefusedIsDroppedNamingItsSend(t *testing.T) {
	got, h := storedResults(t, 2, &pgconn.PgError{Code: "23514", Message: "the outbox row breaks a check"}, true)
	if want := []string{"prompt:implementer start"}; !slices.Equal(got.facts, want) || got.attempts != 1 || len(got.joined) != 0 {
		t.Fatalf("stored facts of the send = %v after %d result writes and joined %v, want %v after one write", got.facts, got.attempts, got.joined, want)
	}
	lines := h.records.of(droppedWorkerEventLine)
	if len(lines) != 1 {
		t.Fatalf("the dropped result is logged %d times, want once; log:\n%s", len(lines), h.logs.String())
	}
	if send, _ := lines[0].attr("send"); send.String() != got.sent.SendID || lines[0].level != slog.LevelError {
		t.Fatalf("the drop is logged at %s naming send %s, want at %s naming %s", lines[0].level, send, slog.LevelError, got.sent.SendID)
	}
}

func TestAnOwedResultIsStoredOnlyAfterItsOwnOutcome(t *testing.T) {
	for _, joins := range []bool{false, true} {
		t.Run(fmt.Sprintf("joined writes %t", joins), func(t *testing.T) {
			h := newBareHarness(t)
			var mu sync.Mutex
			attempts := 0
			var marks []string
			h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
				if event.Kind != workerevent.PromptResult {
					return nil
				}
				mu.Lock()
				defer mu.Unlock()
				attempts++
				if attempts == 1 {
					return &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
				}
				marked := ""
				if p := h.store.load(h.token).Pending; p != nil {
					marked = p.MarkedBy
				}
				marks = append(marks, marked)
				return nil
			}
			if joins {
				h.deps.WorkerEventsWith = func(ctx context.Context, events []workerevent.Event, write func(context.Context) error) error {
					if err := write(ctx); err != nil {
						return err
					}
					for _, event := range events {
						if err := h.deps.WorkerEvent(ctx, event); err != nil {
							return err
						}
					}
					return nil
				}
			}
			c := queuedClaim()
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)
			kept, release := make(chan string, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			t.Cleanup(unblock)
			h.m.sendAsked = func() {
				kept <- "kept"
				<-release
			}
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "the task"}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the failed result kept before its acknowledgement", kept)
			if p := h.store.load(h.token).Pending; p == nil || p.MarkedBy != "" {
				t.Fatalf("the delivery was marked before its acknowledgement: %+v", p)
			}
			if err := h.m.Handle(h.ctx, StreamAnswered{Claim: h.token, Model: "test/model", Generation: h.generation()}); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			early := slices.Clone(marks)
			mu.Unlock()
			unblock()
			h.m.Wait()
			sent := h.wantPrompts(1)[0]
			mu.Lock()
			defer mu.Unlock()
			if len(early) != 0 || !slices.Equal(marks, []string{sent.SendID}) {
				t.Fatalf("results stored before the acknowledgement with the delivery marked by %q, and after it by %q; want none before and one marked by %s",
					early, marks, sent.SendID)
			}
		})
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
		if _, err := h.store.PutClaim(h.ctx, c); err != nil {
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

type imageRuntime struct {
	*fake.Runtime
	images map[string]string
}

func (r imageRuntime) WorkerImageReference(issue string) (string, bool) {
	image, found := r.images[issue]
	return image, found
}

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
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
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
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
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

func TestAPlanDefinedRolesLaunchKeepsItsModelAndItsPromptsNameAReason(t *testing.T) {
	const planned claim.Role = "code-checker"
	h := newBareHarness(t)
	events := workerFacts(h)
	h.deps.WorkerRelease = "v1"
	h.token = claim.Token("legion-legion-legion-209-" + planned)
	h.specs.runsPlanRole("claude-opus-4-5")
	c := queuedClaim()
	c.Token, c.Role = h.token, planned
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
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

func factsOf(events []workerevent.Event, send string) []string {
	var facts []string
	for _, event := range events {
		if event.Send == send {
			facts = append(facts, event.Kind+":"+event.Reason+event.Outcome)
		}
	}
	return facts
}

const (
	readDelivered    = "delivered"
	readNotDelivered = "not delivered"
	readUnknown      = "unknown"
)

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

func delivered(events []workerevent.Event, send string) bool {
	return sendReading(events, send) == readDelivered
}

func unknown(events []workerevent.Event, send string) bool {
	return len(factsOf(events, send)) > 0 && sendReading(events, send) == readUnknown
}
