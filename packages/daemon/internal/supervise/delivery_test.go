package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type observedGitHubStep struct {
	enrollment, step, previous, role string
	active                           bool
	prompts                          int
}

type githubStepEnroller struct {
	Enroller
	calls   chan observedGitHubStep
	prompts func() []fake.Prompt
	mu      sync.Mutex
	end     func(observedGitHubStep) error
	last    observedGitHubStep
}

func (e *githubStepEnroller) SetGitHubRoleStep(_ context.Context, enrollment, step, previous, role string, active bool) error {
	update := observedGitHubStep{enrollment, step, previous, role, active, len(e.prompts())}
	e.mu.Lock()
	defer e.mu.Unlock()
	if active && previous != e.last.step {
		return fmt.Errorf("previous step = %q, want %q", previous, e.last.step)
	}
	if !active && e.end != nil {
		if err := e.end(update); err != nil {
			e.calls <- update
			return err
		}
	}
	if active || e.last.step == step {
		e.last = update
	}
	e.calls <- update
	return nil
}

func (e *githubStepEnroller) GitHubRoleStep(context.Context, string) (string, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.last.step, e.last.active, nil
}

func TestDaemonRecordsGitHubRoleBeforePromptAndEndsItAtRetirement(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := &githubStepEnroller{Enroller: h.withSecrets(), calls: make(chan observedGitHubStep, 8), prompts: h.prompts}
	h.deps.Secrets = broker
	h.start(h.store.load(h.token))
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	h.must(RequestDeliver{Claim: testToken, Task: "check the change"})
	first := h.wantPrompts(1)[0].DeliveryID
	select {
	case call := <-broker.calls:
		if call.enrollment != "enr-1" || call.step != first || call.role != "implementer" || !call.active || call.prompts != 0 {
			t.Fatalf("first role update = %+v, want active assignment before the prompt", call)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamTurnEnd{Claim: testToken})
		h.settle(h.m)
		select {
		case end := <-broker.calls:
			if end.enrollment != call.enrollment || end.step != call.step || end.active || end.prompts != 1 {
				t.Fatalf("end = %+v, want the same inactive step after the prompt", end)
			}
		default:
			t.Fatalf("the daemon did not end the role for delivery %s", first)
		}
		h.must(RequestDeliver{Claim: testToken, Role: "reviewer", Task: "review the change"})
		second := h.wantPrompts(2)[1].DeliveryID
		select {
		case next := <-broker.calls:
			if next.step != second || next.previous != first || next.role != "reviewer" || !next.active || next.prompts != 1 {
				t.Fatalf("next role update = %+v, want reviewer assigned before second prompt", next)
			}
		default:
			t.Fatal("the daemon did not record the new role")
		}
		wantSteps := []fake.GitHubSessionStep{
			{EnrollmentID: "enr-1", StepID: first, Active: true},
			{EnrollmentID: "enr-1", StepID: first},
			{EnrollmentID: "enr-1", StepID: second, Active: true},
		}
		if got := h.conn.GitHubSessionSteps(); !slices.Equal(got, wantSteps) {
			t.Fatalf("socket lifecycle = %+v, want %+v", got, wantSteps)
		}
	default:
		t.Fatalf("the daemon sent delivery %s before authorizing a GitHub role step", first)
	}
}

func TestBrokerRoleEndCannotBlockDeliveryRetirement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		first error
		retry bool
	}{
		{"enrollment already ended", &cipher.APIError{Status: 403, Code: "NOT_ENROLLING_CREDENTIAL"}, false},
		{"broker outage", &cipher.APIError{Status: 503, Code: "UNAVAILABLE"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			var attempts atomic.Int32
			broker := &githubStepEnroller{Enroller: h.withSecrets(), calls: make(chan observedGitHubStep, 8), prompts: h.prompts}
			broker.end = func(call observedGitHubStep) error {
				steps := h.conn.GitHubSessionSteps()
				if !slices.Contains(steps, fake.GitHubSessionStep{EnrollmentID: call.enrollment, StepID: call.step}) {
					t.Error("the daemon tried to end the broker grant before stopping the shim socket")
				}
				if attempts.Add(1) == 1 {
					return tc.first
				}
				return nil
			}
			h.deps.Secrets = broker
			h.start(h.store.load(h.token))
			h.launch()
			h.helloWithIdentity()
			h.register()
			h.ready()
			h.must(RequestDeliver{Claim: testToken, Task: "check the change"})
			h.wantPrompts(1)
			h.must(StreamTurnStart{Claim: testToken})
			if err := h.handle(StreamTurnEnd{Claim: testToken}); err != nil || h.claim().Pending != nil {
				t.Errorf("turn end err=%v, pending after turn end=%t; want retirement despite Cipher refusal", err, h.claim().Pending != nil)
			}
			h.settle(h.m)
			if got := attempts.Load(); got != 1 {
				t.Errorf("broker saw %d end attempts before the retry delay, want one", got)
			}
			h.advance(revokeRetryDelay)
			want := int32(1)
			if tc.retry {
				want++
			}
			if got := attempts.Load(); got != want {
				t.Errorf("broker saw %d end attempts after the retry delay, want %d", got, want)
			}
		})
	}
}

func TestRetiredGitHubRoleStepEndsAfterDaemonRestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var unavailable atomic.Bool
	unavailable.Store(true)
	broker := &githubStepEnroller{Enroller: h.withSecrets(), calls: make(chan observedGitHubStep, 8), prompts: h.prompts}
	broker.end = func(observedGitHubStep) error {
		if unavailable.Load() {
			return &cipher.APIError{Status: 503, Code: "UNAVAILABLE"}
		}
		return nil
	}
	h.deps.Secrets = broker
	h.start(h.store.load(h.token))
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	h.must(RequestDeliver{Claim: testToken, Task: "check the change"})
	step := h.wantPrompts(1)[0].DeliveryID
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	if h.store.load(h.token).Pending != nil {
		t.Fatal("Cipher outage kept the delivery pending")
	}
	start, end := <-broker.calls, <-broker.calls
	if !start.active || start.step != step || end.active || end.enrollment != start.enrollment || end.step != step {
		t.Fatalf("expected an attempted end of the retired step during the outage: start=%+v end=%+v", start, end)
	}
	h.restart()
	unavailable.Store(false)
	h.helloWithIdentity()
	h.advance(revokeRetryDelay)
	if got, active, err := broker.GitHubRoleStep(h.ctx, start.enrollment); got != step || active || err != nil {
		t.Fatalf("retired step %s still authorized after restart and broker recovery: step=%q active=%t err=%v", step, got, active, err)
	}
	if got := h.store.load(h.token).GitHubRoleEnds; len(got) != 0 {
		t.Fatalf("the settled end is still recorded: %+v", got)
	}
}

func TestFailedRetirementDoesNotPublishItsGitHubRoleEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := &githubStepEnroller{Enroller: h.withSecrets(), calls: make(chan observedGitHubStep, 8), prompts: h.prompts}
	h.deps.Secrets = broker
	h.start(h.store.load(h.token))
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	h.must(RequestDeliver{Claim: testToken, Task: "deliver"})
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: testToken})
	h.store.fail("RetireDelivery", context.DeadlineExceeded)
	if err := h.handle(StreamTurnEnd{Claim: testToken}); err == nil {
		t.Fatal("fixture did not fail the retirement write")
	}
	h.must(StreamTurnStart{Claim: testToken})
	if c := h.store.load(h.token); c.Pending == nil || len(c.GitHubRoleEnds) != 0 {
		t.Fatalf("ordinary claim write published an uncommitted retirement: pending=%v ends=%+v", c.Pending, c.GitHubRoleEnds)
	}
	h.store.fail("RetireDelivery", nil)
	h.must(StreamTurnEnd{Claim: testToken})
	h.settle(h.m)
	start := <-broker.calls
	if got, active, err := broker.GitHubRoleStep(h.ctx, start.enrollment); got != start.step || active || err != nil {
		t.Fatalf("ordinary write lost the owed role end before retirement: step=%q active=%t err=%v", got, active, err)
	}
}

func TestFailedGitHubRoleAcknowledgementRetainsTheExactPair(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := &githubStepEnroller{Enroller: h.withSecrets(), calls: make(chan observedGitHubStep, 8), prompts: h.prompts}
	h.deps.Secrets = broker
	end := GitHubRoleEnd{Enrollment: "enrollment", Step: "retired-step"}
	c := h.store.load(h.token)
	c.GitHubRoleEnds = []GitHubRoleEnd{end}
	if err := h.store.PutDelivery(h.ctx, c.Token, Delivery{ID: end.Step}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.RetireDelivery(h.ctx, c, end.Step); err != nil {
		t.Fatal(err)
	}
	h.store.fail("PutClaim", context.DeadlineExceeded)
	h.store.fail("ClearGitHubRoleEnd", context.DeadlineExceeded)
	h.start(h.store.load(h.token))
	h.settle(h.m)
	if got := h.claim().GitHubRoleEnds; !slices.Equal(got, []GitHubRoleEnd{end}) {
		t.Fatalf("failed acknowledgement changed the owed pair: %+v", got)
	}
	h.store.fail("PutClaim", nil)
	h.store.fail("ClearGitHubRoleEnd", nil)
	h.advance(revokeRetryDelay)
	if got := h.store.load(h.token).GitHubRoleEnds; len(got) != 0 {
		t.Fatalf("acknowledgement did not retry: %+v", got)
	}
}

func TestOldPodShimStillReceivesWorkWithoutGitHubRoleRPC(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := &githubStepEnroller{Enroller: h.withSecrets(), calls: make(chan observedGitHubStep, 8), prompts: h.prompts}
	h.deps.Secrets = broker
	h.start(h.store.load(h.token))
	h.launch()
	h.conn.SetSupportsGitHubRoleStep(false)
	h.helloWithIdentity()
	h.register()
	h.ready()
	h.must(RequestDeliver{Claim: testToken, Task: "push the old pane's unpushed work"})
	h.wantPrompts(1)
	select {
	case call := <-broker.calls:
		t.Fatalf("an old shim caused a GitHub broker role update: %+v", call)
	default:
	}
	if steps := h.conn.GitHubSessionSteps(); len(steps) != 0 {
		t.Fatalf("sent the new frame to an old shim: %+v", steps)
	}
}

func TestCurrentPodShimReceivesNoWorkUntilEnrolled(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	enroller := h.withSecrets()
	enroller.enrollErr = &cipher.APIError{Status: 503, Code: "UNAVAILABLE"}
	broker := &githubStepEnroller{Enroller: enroller, calls: make(chan observedGitHubStep, 8), prompts: h.prompts}
	h.deps.Secrets = broker
	h.start(h.store.load(h.token))
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	_ = h.handle(RequestDeliver{Claim: testToken, Task: "must wait for enrollment"})
	h.wantPrompts(0)
}

func TestFailedTmuxClaimWritesExactStopWithClearedLocator(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	c := h.store.load(h.token)
	c.Locator.Runtime = runtime.RuntimeTmux
	c.Locator.GitHubEnrollmentID = "01234567-89ab-4cde-8123-0123456789ab"
	want := *c.Locator
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.m.mu.Lock()
	err := h.m.fail(h.ctx, FailureCause("fixture"), "failed with a running tmux pane")
	h.m.unlock()
	if err != nil {
		t.Fatal(err)
	}
	got := h.store.load(h.token)
	if got.Locator != nil || got.State != StateFailed {
		t.Fatalf("failure did not clear the locator: %+v", got.Locator)
	}
	if !reflect.DeepEqual(got.TmuxStopsOnWrite, []runtime.Locator{want}) {
		t.Fatal("the failure write did not carry its exact tmux stop locator")
	}
}

type tmuxRoleEnroller struct{ githubStepEnroller }

func (*tmuxRoleEnroller) RequiresGitHubLaunch() bool { return true }

func TestEarlierTmuxLocatorCannotReceiveARolePrompt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.deps.Secrets = &tmuxRoleEnroller{}
	h.start(h.store.load(h.token))
	h.launch()
	h.connect()
	h.register()
	h.ready()
	_ = h.handle(RequestDeliver{Claim: testToken, Task: "old pane must not run"})
	h.wantPrompts(0)
}

func TestATaskQueuedBeforeReadyIsDeliveredOnceAtReady(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	queued := h.pending()
	if stored, ok := h.store.delivery(testToken); !ok || stored.ID != queued.ID || stored.Task != "implement the plan" {
		t.Fatalf("stored delivery %+v, want the queued task", stored)
	}
	h.connect()
	h.register()
	h.wantPrompts(0)

	h.ready()

	sent := h.wantPrompts(1)[0]
	if sent.DeliveryID != queued.ID || sent.Message != "implement the plan" {
		t.Errorf("sent %+v, want the queued task under its delivery id", sent)
	}
	if h.pending().DeliveredAt.IsZero() {
		t.Error("the acknowledged delivery has no DeliveredAt")
	}
	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	if h.pending().ConfirmedAt.IsZero() {
		t.Error("the turn did not confirm the delivery")
	}
	if stored, _ := h.store.delivery(testToken); stored.ConfirmedAt.IsZero() {
		t.Error("the confirmation was not persisted")
	}

	h.must(StreamTurnEnd{Claim: testToken})

	h.wantState(StateIdle)
	if p := h.claim().Pending; p != nil {
		t.Errorf("pending %+v after its turn ended, want none", p)
	}
	if _, ok := h.store.delivery(testToken); ok {
		t.Error("the store still holds the delivery its turn finished")
	}
	h.advance(10 * testRPC)
	h.wantPrompts(1)
	h.wantBudgets(Budgets{})
}

func TestARetiredTasksEntryStaysOnTheClaimAndAResumeLeavesIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "test it", Generation: 7, Entry: 1})
	if p := h.pending(); p.Entry != 1 {
		t.Fatalf("the queued delivery carries entry %d, want the start's 1", p.Entry)
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.Entry != 1 {
		t.Fatalf("the stored delivery is %+v, want it to carry entry 1: a restart reads the entry back", stored)
	}
	h.must(StreamTurnStart{Claim: testToken})
	if got := h.claim().ServingEntry(""); got != 1 {
		t.Fatalf("during the task's turn the claim serves entry %d, want 1", got)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if stored := h.store.load(testToken); stored.ServedEntry != 1 || stored.ServingGeneration != 7 {
		t.Fatalf("after the turn the stored claim serves entry %d of run %d, want 1 of 7",
			stored.ServedEntry, stored.ServingGeneration)
	}
	if got := h.claim().ServingEntry(""); got != 1 {
		t.Fatalf("after the turn the claim serves entry %d, want 1: its next turn's completion is still this entry's", got)
	}

	h.must(RequestDeliver{Claim: testToken, Task: "resume the phase", Generation: 8})
	h.must(StreamTurnStart{Claim: testToken})
	if got := h.claim().ServingEntry(""); got != 1 {
		t.Fatalf("during the resume's turn the claim serves entry %d, want the 1 it was given: a resume hands out none", got)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if stored := h.store.load(testToken); stored.ServedEntry != 1 || stored.ServingGeneration != 8 {
		t.Fatalf("after the resume the stored claim serves entry %d of run %d, want 1 of 8",
			stored.ServedEntry, stored.ServingGeneration)
	}
}

func TestARetiredLooksTaskLeavesItsLookOnTheClaimUntilAnotherLooksTask(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 10, 19, 6, 0, 0, 0, time.UTC)
	look := CheckLook{Look: 2, OpenedAt: opened}
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "Production check of LEGION-209.", Generation: 7, CheckLook: look, LookID: "LOOKIDOFLOOKTWO"})
	if p := h.pending(); p.CheckLook != look || p.LookID != "LOOKIDOFLOOKTWO" {
		t.Fatalf("the queued delivery carries look %+v and look id %q, want the start's %+v and %q", p.CheckLook, p.LookID, look, "LOOKIDOFLOOKTWO")
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.CheckLook != look || stored.LookID != "LOOKIDOFLOOKTWO" {
		t.Fatalf("the stored delivery is %+v, want it to carry %+v and look id %q: a restart reads the look back", stored, look, "LOOKIDOFLOOKTWO")
	}
	h.must(StreamTurnStart{Claim: testToken})
	if got := h.claim().ServingCheck(); got != look {
		t.Fatalf("during the look's turn the claim serves %+v, want %+v", got, look)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if stored := h.store.load(testToken); stored.ServingCheckLook != look {
		t.Fatalf("after the turn the stored claim serves look %+v, want %+v", stored.ServingCheckLook, look)
	}
	if got := h.claim().ServingCheck(); got != look {
		t.Fatalf("after the turn the claim serves look %+v, want %+v: its next turn's report is still this look's", got, look)
	}

	h.must(RequestDeliver{Claim: testToken, Task: "Continue Workflow. Issue: LEGION-209. Phase: testing.", Generation: 8, Phase: phase.Testing, Entry: 2})
	h.must(StreamTurnStart{Claim: testToken})
	if got := h.claim().ServingCheck(); got != look {
		t.Fatalf("during the phase task's turn the claim serves look %+v, want %+v", got, look)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if stored := h.store.load(testToken); stored.ServingCheckLook != look {
		t.Fatalf("after the phase task's turn the stored claim serves look %+v, want %+v", stored.ServingCheckLook, look)
	}
	next := CheckLook{Look: 3, OpenedAt: opened}
	h.must(RequestDeliver{Claim: testToken, Task: "check again", Generation: 8, CheckLook: next})
	h.must(StreamTurnStart{Claim: testToken})
	if got := h.claim().ServingCheck(); got != next {
		t.Fatalf("during the next look's turn the claim serves %+v, want %+v", got, next)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if got, stored := h.claim().ServingCheck(), h.store.load(testToken).ServingCheckLook; got != next || stored != next {
		t.Fatalf("after the next look the claim serves %+v, stored %+v, want %+v", got, stored, next)
	}
}

func TestARetiredRetrosTaskLeavesItsRunOnTheClaimAndAPhaseTaskTakesItBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "Continue Closed. Issue: LEGION-209. Phase: retro.", Generation: 7, RetroRun: 7})
	if p := h.pending(); p.RetroRun != 7 {
		t.Fatalf("the queued delivery carries retro run %d, want the start's 7", p.RetroRun)
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.RetroRun != 7 {
		t.Fatalf("the stored delivery is %+v, want it to carry retro run 7: a restart reads the run back", stored)
	}
	h.must(StreamTurnStart{Claim: testToken})
	if got := h.claim().ServingRetro(); got != 7 {
		t.Fatalf("during the retro's turn the claim serves retro run %d, want 7", got)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if stored := h.store.load(testToken); stored.ServingRetroRun != 7 {
		t.Fatalf("after the turn the stored claim serves retro run %d, want 7", stored.ServingRetroRun)
	}
	if got := h.claim().ServingRetro(); got != 7 {
		t.Fatalf("after the turn the claim serves retro run %d, want 7: its next turn's report is still this retro's", got)
	}

	h.must(RequestDeliver{Claim: testToken, Task: "Continue Workflow. Issue: LEGION-209. Phase: testing.", Generation: 8, Phase: phase.Testing, Entry: 2})
	h.must(StreamTurnStart{Claim: testToken})
	if got := h.claim().ServingRetro(); got != 0 {
		t.Fatalf("during the phase task's turn the claim serves retro run %d, want none: its completion is the phase's", got)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if stored := h.store.load(testToken); stored.ServingRetroRun != 0 {
		t.Fatalf("after the phase task's turn the stored claim serves retro run %d, want none", stored.ServingRetroRun)
	}
}

func TestAClaimServingARetroKeepsItAcrossARestartAndARelaunchOfItsSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "Continue Closed. Issue: LEGION-209. Phase: retro.", Generation: 7, RetroRun: 7})
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	if got := h.claim().ServingRetro(); got != 7 {
		t.Fatalf("after the retro's turn the claim serves retro run %d, want 7", got)
	}

	h.restart()
	if got := h.claim().ServingRetro(); got != 7 {
		t.Fatalf("after a daemon restart the claim serves retro run %d, want the 7 the store held", got)
	}

	before := h.generation()
	h.must(RequestSuspend{Claim: testToken, Reason: "the idle pod was released", By: SuspendedByReleased})
	h.must(RequestRuleResume{Claim: testToken, Reason: "a wake for the retro's finding"})
	h.wantCalls("Resume", 1)
	h.relaunched()
	if h.generation() == before {
		t.Fatalf("the claim is at launch %d after the resume, want another launch of the kept session", h.generation())
	}
	if got := h.claim().ServingRetro(); got != 7 {
		t.Fatalf("after a relaunch in the kept session the claim serves retro run %d, want 7", got)
	}
}

func TestARetroAndALookOfOneClaimAreServedInTurn(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)
	look := CheckLook{Look: 2, OpenedAt: opened}
	const lookTask, retroTask = "Production check of LEGION-209.", "Continue Closed. Issue: LEGION-209. Phase: retro."
	lookTurn := func(h *harness) {
		h.must(RequestDeliver{Claim: testToken, Task: lookTask, Generation: 7, CheckLook: look})
	}
	retroTurn := func(h *harness) {
		h.must(RequestDeliver{Claim: testToken, Task: retroTask, Generation: 7, RetroRun: 7})
	}
	t.Run("a retro queued behind a look's running turn", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		lookTurn(h)
		h.must(StreamTurnStart{Claim: testToken})
		retroTurn(h)
		if got, serving := h.claim().ServingCheck(), h.claim().ServingRetro(); got != look || serving != 0 {
			t.Fatalf("while the look's turn runs the claim serves look %+v and retro run %d, want %+v and none: the retro's task is not taken yet", got, serving, look)
		}
		h.must(StreamTurnEnd{Claim: testToken})
		h.must(StreamTurnStart{Claim: testToken})
		if got, serving := h.claim().ServingCheck(), h.claim().ServingRetro(); serving != 7 || got != look {
			t.Fatalf("while the retro's own turn runs the claim serves retro run %d and look %+v, want 7 and %+v", serving, got, look)
		}
		h.must(StreamTurnEnd{Claim: testToken})
		if stored := h.store.load(testToken); stored.ServingRetroRun != 7 || stored.ServingCheckLook != look {
			t.Fatalf("after the retro's turn the stored claim serves retro run %d and look %+v, want 7 and %+v", stored.ServingRetroRun, stored.ServingCheckLook, look)
		}
	})
	t.Run("a look queued behind a retro's running turn", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		retroTurn(h)
		h.must(StreamTurnStart{Claim: testToken})
		lookTurn(h)
		if got, serving := h.claim().ServingRetro(), h.claim().ServingCheck(); got != 7 || serving != (CheckLook{}) {
			t.Fatalf("while the retro's turn runs the claim serves retro run %d and look %+v, want 7 and none: the look's task is not taken yet", got, serving)
		}
		h.must(StreamTurnEnd{Claim: testToken})
		h.must(StreamTurnStart{Claim: testToken})
		if got, serving := h.claim().ServingRetro(), h.claim().ServingCheck(); got != 0 || serving != look {
			t.Fatalf("while the look's own turn runs the claim serves retro run %d and look %+v, want none and %+v", got, serving, look)
		}
		h.must(StreamTurnEnd{Claim: testToken})
		if stored := h.store.load(testToken); stored.ServingRetroRun != 0 || stored.ServingCheckLook != look {
			t.Fatalf("after the look's turn the stored claim serves retro run %d and look %+v, want none and %+v", stored.ServingRetroRun, stored.ServingCheckLook, look)
		}
	})
}

func TestATaskOfARetroAfterACloseIsSentOnlyWhileThatRetroIsOpen(t *testing.T) {
	t.Parallel()
	const retroTask, retroID = "Continue Closed. Issue: LEGION-209. Phase: retro.", "outbox:31"
	for _, window := range []struct {
		name   string
		before func(h *harness) int
		after  func(h *harness)
		free   ClaimState
	}{
		{name: "waiting for the ready of a process that is launching", before: func(h *harness) int {
			h.reach(StateRegistered)
			return 0
		}, after: func(h *harness) { h.ready() }, free: StateReady},
		{name: "queued behind the running turn of another task", before: func(h *harness) int {
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "Continue Workflow. Issue: LEGION-209. Phase: implementing.",
				Phase: phase.Implementing, Generation: 8, Entry: 2})
			h.must(StreamTurnStart{Claim: testToken})
			return 1
		}, after: func(h *harness) { h.must(StreamTurnEnd{Claim: testToken}) }, free: StateIdle},
	} {
		for _, answer := range []struct {
			name string
			open bool
		}{
			{name: "the retro is open: its task is sent", open: true},
			{name: "a todo ended the retro: its task is dropped", open: false},
		} {
			t.Run(window.name+", "+answer.name, func(t *testing.T) {
				h := newBareHarness(t)
				var asked []RetroRun
				h.deps.RetroAfterCloseHolds = func(_ context.Context, issue string, run RetroRun) (bool, error) {
					if issue != "LEGION-209" {
						t.Errorf("asked whether a retro of %s is open, want the claim's issue LEGION-209", issue)
					}
					asked = append(asked, run)
					return answer.open, nil
				}
				c := queuedClaim()
				if err := h.store.PutClaim(h.ctx, c); err != nil {
					t.Fatal(err)
				}
				h.start(c)
				sent := window.before(h)
				h.must(RequestDeliver{Claim: testToken, ID: retroID, Task: retroTask, Generation: 7, RetroRun: 7})
				h.wantPrompts(sent)
				if p := h.pending(); p.ID != retroID || p.RetroRun != 7 || !p.DeliveredAt.IsZero() {
					t.Fatalf("the claim holds %+v before the wait ends, want the retro's task %s of run 7, unsent", p, retroID)
				}

				window.after(h)
				if answer.open {
					if last := h.wantPrompts(sent + 1)[sent]; last.DeliveryID != retroID || last.Message != retroTask {
						t.Fatalf("sent %+v, want the retro's task under %s", last, retroID)
					}
				} else {
					h.wantPrompts(sent)
					h.wantState(window.free)
					if p := h.claim().Pending; p != nil {
						t.Fatalf("the claim still holds %+v, want the retro's task retired", p)
					}
					if stored, ok := h.store.delivery(testToken); ok {
						t.Fatalf("the store still holds the delivery %+v, want it retired", stored)
					}
					if lines := h.logs.lines("a retro of no phase that no longer holds", "delivery="+retroID, "run=7"); len(lines) != 1 {
						t.Fatalf("the log says of the drop %q, want one line naming the delivery and the run", lines)
					}
				}
				if len(asked) == 0 || slices.ContainsFunc(asked, func(run RetroRun) bool { return run != 7 }) {
					t.Fatalf("the send asked about retro runs %v, want run 7 alone: only the retro's task is asked about", asked)
				}
			})
		}
	}
}

func TestADeliveryToAnIdleClaimIsSentAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.must(RequestDeliver{Claim: testToken, Task: "the next task"})
	if sent := h.wantPrompts(2)[1]; sent.Message != "the next task" {
		t.Errorf("sent %+v, want the next task", sent)
	}
	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	if h.pending().ConfirmedAt.IsZero() {
		t.Error("the idle claim's turn did not confirm its delivery")
	}
}

func TestATaskGivenBeforeReadyWaitsForReady(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateQueued, StateLaunching, StateShimConnected, StateRegistered} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)

			h.must(RequestDeliver{Claim: testToken, Task: "the task"})

			h.wantPrompts(0)
			h.wantState(state)
			h.reach(StateReady)
			if sent := h.wantPrompts(1)[0]; sent.Message != "the task" || sent.DeliveryID != h.pending().ID {
				t.Errorf("sent %+v at ready, want the task queued before it", sent)
			}
		})
	}
}

func TestASecondDeliveryWhileOneIsPendingIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "row-1"})
	if !h.pending().ConfirmedAt.IsZero() {
		t.Fatalf("the pending delivery at ready is confirmed %+v, want the untaken task this test is about", h.pending())
	}

	err := h.handle(RequestDeliver{Claim: testToken, Task: "another", ID: "row-2"})

	var refused *RefusedError
	if !errors.As(err, &refused) || !errors.Is(err, ErrDeliveryPending) || err.Error() != "deliver refused: a delivery is already pending" {
		t.Fatalf("a second delivery returned %v, want the pending-delivery refusal", err)
	}
	if h.pending().Task != "implement the plan" {
		t.Errorf("pending %+v, want the first task kept", h.pending())
	}
}

func TestANewerTaskTakesThePlaceOfOneATurnHasTaken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	if h.pending().ConfirmedAt.IsZero() {
		t.Fatalf("the pending delivery at working is %+v, want the task this turn took", h.pending())
	}
	sentBefore := len(h.prompts())

	h.must(RequestDeliver{Claim: testToken, Task: "the newer phase start", ID: "row-2", Generation: 8})

	if got := h.pending(); got.Task != "the newer phase start" || got.Generation != 8 {
		t.Fatalf("pending %+v, want the newer task in the taken one's place", got)
	}
	if sent := len(h.prompts()); sent != sentBefore {
		t.Fatalf("%d prompts while the turn runs, want the %d sent before it: the newer task waits for a turn that can take it",
			sent, sentBefore)
	}

	h.must(StreamTurnEnd{Claim: testToken})

	sent := h.prompts()
	if len(sent) != sentBefore+1 || sent[len(sent)-1].Message != "the newer phase start" {
		t.Fatalf("prompts %+v, want the newer task sent once at the turn's end", sent)
	}
}

func TestASendWithNoConnectionRequeuesWithoutACharge(t *testing.T) {
	t.Parallel()
	for _, state := range prompted {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			base := len(h.prompts())
			h.conns.Remove(testToken)

			h.must(RequestDeliver{Claim: testToken, Task: "the task"})

			h.wantPrompts(base)
			h.wantBudgets(Budgets{})
			if !h.pending().DeliveredAt.IsZero() {
				t.Error("a delivery with no connection reads as delivered")
			}
			if lines := h.logs.lines("no connection"); len(lines) != 1 {
				t.Errorf("logged %v, want the missing connection once", lines)
			}

			h.connect()

			if sent := h.wantPrompts(base + 1)[base]; sent.DeliveryID != h.pending().ID {
				t.Errorf("sent %+v, want the queued delivery", sent)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

func TestATransportErrorRequeuesWithoutACharge(t *testing.T) {
	t.Parallel()
	for _, state := range prompted {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			base := len(h.prompts())
			h.conn.FailPrompt(errBoom)

			h.must(RequestDeliver{Claim: testToken, Task: "the task"})

			first := h.wantPrompts(base + 1)[base]
			h.wantBudgets(Budgets{})
			if !h.pending().DeliveredAt.IsZero() {
				t.Error("a lost delivery reads as delivered")
			}
			h.advance(10 * testRPC)
			h.wantPrompts(base + 1)

			h.conn.FailPrompt(nil)
			h.connect()

			if second := h.wantPrompts(base + 2)[base+1]; second.DeliveryID != first.DeliveryID {
				t.Errorf("re-sent under %s, want the same delivery id %s", second.DeliveryID, first.DeliveryID)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

func TestARefusedPromptIsChargedAndRetriedAtTheNextSweep(t *testing.T) {
	t.Parallel()
	for _, state := range prompted {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			base := len(h.prompts())
			h.conn.RefusePrompt("the model provider refused the request")

			h.must(RequestDeliver{Claim: testToken, Task: "the task"})

			first := h.wantPrompts(base + 1)[base]
			h.wantBudgets(Budgets{PromptFailures: 1})
			if p := h.pending(); p.ID != first.DeliveryID || !p.DeliveredAt.IsZero() {
				t.Errorf("pending %+v, want the refused delivery queued under its own id", p)
			}
			h.advance(10 * testRPC)
			h.wantPrompts(base + 1)
			h.wantState(state)

			h.conn.FailPrompt(nil)
			h.observe(runtime.Alive)

			if second := h.wantPrompts(base + 2)[base+1]; second.DeliveryID != first.DeliveryID {
				t.Errorf("re-sent under %s, want %s", second.DeliveryID, first.DeliveryID)
			}
			h.wantBudgets(Budgets{PromptFailures: 1})
		})
	}
}

func TestAnAgentThatRefusesEveryPromptRunsOutOfItsBudget(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	refusing := h.locator()
	h.conn.RefusePrompt("the model provider refused the request")
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.observe(runtime.Alive)
	h.wantBudgets(Budgets{PromptFailures: 2})

	h.observe(runtime.Alive)

	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != refusing {
		t.Errorf("suspended %+v, want the refusing process", suspend.Locator)
	}
	h.wantCalls("Resume", 1)
	h.wantBudgets(Budgets{PromptRetires: 1})
	h.wantState(StateLaunching)
}

func TestABusyAgentsRefusalOfTheSendIsChargedNothingAndItsTurnsEndSendsTheTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.conn.FailPrompt(busyRefusal())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	task := h.pending().ID

	for sent := 1; sent <= 4; sent++ {
		if prompt := h.wantPrompts(base + sent)[base+sent-1]; prompt.DeliveryID != task {
			t.Fatalf("send %d went under %s, want the task's %s", sent, prompt.DeliveryID, task)
		}
		h.wantBudgets(Budgets{})
		h.wantCalls("Suspend", 0)
		if p := h.pending(); p.ID != task || !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after busy refusal %d the task is %+v, want it waiting unread", sent, p)
		}
		h.must(StreamTurnStart{Claim: testToken})
		if run := h.claim().ServingRun(); run != 0 {
			t.Fatalf("during the notice's turn the claim serves run %d, want none: the agent never read the task", run)
		}
		if sent == 4 {
			h.conn.FailPrompt(nil)
		}
		h.must(StreamTurnEnd{Claim: testToken})
	}

	if prompt := h.wantPrompts(base + 5)[base+4]; prompt.DeliveryID != task {
		t.Fatalf("the send after the last notice went under %s, want the task's %s", prompt.DeliveryID, task)
	}
	h.must(StreamTurnStart{Claim: testToken})
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("during the task's turn the claim serves run %d, want the task's 7", run)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the task's turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	h.wantBudgets(Budgets{})
	h.wantCalls("Suspend", 0)
	h.wantState(StateIdle)
}

func TestATurnEndTheDaemonNeverSawBeginSendsTheTaskItHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		miss func(h *harness) ClaimState
	}{
		{name: "the send answered busy", miss: func(h *harness) ClaimState {
			h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Generation: 7})
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
			return StateWorking
		}},
		{name: "the send lost on the way", miss: func(h *harness) ClaimState {
			h.conn.FailPrompt(errors.New("the frame was lost on the way"))
			h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Generation: 7})
			h.conn.FailPrompt(nil)
			return StateReady
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			base := len(h.prompts())

			state := tc.miss(h)
			if p := h.pending(); p.Task != "the phase task" || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
				t.Fatalf("after the send that reached no turn the task is %+v, want it waiting unread", p)
			}
			h.wantPrompts(base + 1)
			h.wantState(state)

			h.must(StreamTurnEnd{Claim: testToken})

			if prompt := h.wantPrompts(base + 2)[base+1]; prompt.DeliveryID != h.pending().ID {
				t.Fatalf("the send after the blind turn went under %s, want the task's %s", prompt.DeliveryID, h.pending().ID)
			}
			h.must(StreamTurnStart{Claim: testToken})
			if run := h.claim().ServingRun(); run != 7 {
				t.Fatalf("during the task's own turn the claim serves run %d, want the task's 7: a completion from it would be refused HANDOFF_NO_RUN", run)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

func TestABusyRefusalAfterTheNoticesTurnConfirmedTheSendIsChargedNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	task := waitFor(t, "the send", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatal(err)
	}
	if p := h.pending(); p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after a turn started with the send in flight = %+v, want it confirmed", p)
	}
	gated.FailPrompt(busyRefusal())
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if p := h.pending(); p.ID != task || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the busy refusal = %+v, want the task waiting unread and unconfirmed", p)
	}
	h.wantBudgets(Budgets{})
	h.wantState(StateWorking)
	if run := h.claim().ServingRun(); run != 0 {
		t.Fatalf("during the notice's turn the claim serves run %d, want none", run)
	}

	gated.FailPrompt(nil)
	gated.release <- struct{}{}
	h.must(StreamTurnEnd{Claim: testToken})
	if sent := gated.Prompts(); len(sent) != 2 || sent[1].DeliveryID != task {
		t.Fatalf("prompts = %+v, want the refused send and its re-send under %s", sent, task)
	}
	h.must(StreamTurnStart{Claim: testToken})
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("during the task's turn the claim serves run %d, want the task's 7", run)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the task's turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	h.wantBudgets(Budgets{})
	h.wantCalls("Suspend", 0)
}

func TestAnAliveSweepSendsAWaitingDelivery(t *testing.T) {
	t.Parallel()
	for _, state := range prompted {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			base := len(h.prompts())
			h.conns.Remove(testToken)
			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			h.observe(runtime.Alive)
			h.wantPrompts(base)

			h.conns.Register(testToken, h.conn)
			h.observe(runtime.Alive)

			if sent := h.wantPrompts(base + 1)[base]; sent.DeliveryID != h.pending().ID {
				t.Errorf("sent %+v, want the waiting delivery", sent)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

func TestAnAckWithNoTurnChargesOneFailureAndKeepsTheDeliveryID(t *testing.T) {
	t.Parallel()
	for _, state := range prompted {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			base := len(h.prompts())
			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			first := h.wantPrompts(base + 1)[base]

			h.advance(testRPC)

			h.wantBudgets(Budgets{PromptFailures: 1})
			if kept := h.pending(); kept.ID != first.DeliveryID {
				t.Fatalf("pending %s after an acknowledged prompt started no turn, want the task's own id %s", kept.ID, first.DeliveryID)
			}
			if stored, _ := h.store.delivery(testToken); stored.ID != first.DeliveryID {
				t.Errorf("stored delivery id %s, want the task's own %s", stored.ID, first.DeliveryID)
			}
			h.wantPrompts(base + 1)
			h.wantState(state)

			h.observe(runtime.Alive)

			if second := h.wantPrompts(base + 2)[base+1]; second.DeliveryID != first.DeliveryID || second.Message != "the task" {
				t.Errorf("re-sent %+v at the sweep, want the task under its own id %s", second, first.DeliveryID)
			}
		})
	}
}

type shimmedConn struct {
	*fake.Conn
	dedupe   shimwire.Dedupe
	mu       sync.Mutex
	sends    []string
	local    bool
	replayed []shimwire.Frame
	owed     []shimwire.Frame
}

func (s *shimmedConn) Prompt(ctx context.Context, send runtime.Send, message string) error {
	s.mu.Lock()
	s.sends = append(s.sends, send.ID)
	local := s.local
	s.mu.Unlock()
	forward, replies := s.dedupe.DaemonFrame(shimwire.Prompt{ID: send.ID, DeliveryID: send.Delivery, Message: message})
	if forward {
		err := s.Conn.Prompt(ctx, send, message)
		response := shimwire.Response{ID: send.ID, Command: shimwire.TypePrompt, Success: err == nil}
		if err == nil && local {
			response.Data = []byte(`{"agentInvoked":false}`)
		}
		owed := s.dedupe.AgentFrame(response)
		s.mu.Lock()
		s.owed = append(s.owed, owed...)
		s.mu.Unlock()
		return err
	}
	if len(replies) == 0 {
		return errors.New("the shim holds the send until Oh My Pi answers the first one")
	}
	s.mu.Lock()
	s.replayed = append(s.replayed, replies[1:]...)
	s.mu.Unlock()
	return nil
}

func (s *shimmedConn) sendID(n int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sends[n-1]
}

func (s *shimmedConn) setLocal(local bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.local = local
}

func (s *shimmedConn) results() []shimwire.PromptResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	var results []shimwire.PromptResult
	for _, f := range s.owed {
		if r, ok := f.(shimwire.PromptResult); ok {
			results = append(results, r)
		}
	}
	s.owed = nil
	return results
}

func (s *shimmedConn) agent(frame shimwire.Frame) { s.dedupe.AgentFrame(frame) }

func (s *shimmedConn) daemonSends() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sends)
}

func (s *shimmedConn) takeReplayed() []shimwire.Frame {
	s.mu.Lock()
	defer s.mu.Unlock()
	replayed := s.replayed
	s.replayed = nil
	return replayed
}

func TestASendAfterTheWaitForTheTurnRanOutStartsNoSecondTurn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	shim := &shimmedConn{Conn: fake.NewConn()}
	h.conns.Register(testToken, shim)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	reached := shim.Prompts()
	if len(reached) != 1 {
		t.Fatalf("Oh My Pi was prompted with %+v, want the task once", reached)
	}
	task := reached[0].DeliveryID

	h.advance(testRPC)
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the wait for the turn ran out = %+v, want the task waiting, unconfirmed", p)
	}
	shim.agent(shimwire.AgentStart{})
	h.observe(runtime.Alive)
	if sends := shim.daemonSends(); sends != 2 {
		t.Fatalf("the daemon sent the task %d times, want twice: once, and again at the sweep after the wait ran out", sends)
	}
	if reached := shim.Prompts(); len(reached) != 1 {
		t.Fatalf("Oh My Pi was prompted with %+v, want the task once: the send after the take-back started a second turn of it", reached)
	}

	h.must(StreamTurnStart{Claim: testToken})
	for _, frame := range shim.takeReplayed() {
		if start, ok := frame.(shimwire.AgentStart); ok {
			h.must(StreamTurnStart{Claim: testToken, DeliveryID: start.DeliveryID})
		}
	}
	if p := h.pending(); p.ID != task || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending during the turn = %+v, want the task %s confirmed by it", p, task)
	}
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("during the turn the claim serves run %d, want the task's 7", run)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	if reached := shim.Prompts(); len(reached) != 1 {
		t.Fatalf("Oh My Pi was prompted with %+v by the end of the turn, want the task once", reached)
	}
}

func TestTheShimsAnswerToASendAfterTheWaitRanOutChargesTheSlowStartOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	shim := &shimmedConn{Conn: fake.NewConn()}
	h.conns.Register(testToken, shim)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	shim.SetStreaming(true)
	h.advance(testRPC)
	h.wantBudgets(Budgets{PromptFailures: 1})

	h.observe(runtime.Alive)
	if sends := shim.daemonSends(); sends != 2 {
		t.Fatalf("the daemon sent the task %d times, want twice: once, and again at the sweep after the wait ran out", sends)
	}
	h.wantState(StateWorking)
	if h.armed(TimerTurn) {
		t.Fatal("a second wait for the turn is armed over the prompt the agent still holds, want none")
	}
	for range 3 {
		h.advance(testRPC)
		h.observe(runtime.Alive)
	}
	h.wantBudgets(Budgets{PromptFailures: 1})
	if reached := shim.Prompts(); len(reached) != 1 {
		t.Fatalf("Oh My Pi was prompted with %+v, want the task once", reached)
	}

	h.must(StreamTurnStart{Claim: testToken})
	if p := h.pending(); p.ConfirmedAt.IsZero() {
		t.Fatalf("pending once the slow turn starts = %+v, want the task confirmed by it", p)
	}
}

func TestAPromptResultOfAnEarlierLaunchSettlesNothingOnceTheRelaunchSendsTheTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	task, dead := h.pending().ID, h.generation()
	h.observe(runtime.Gone)
	h.relaunched()
	if p := h.pending(); p.ID != task || p.DeliveredAt.IsZero() || h.generation() == dead {
		t.Fatalf("pending after the relaunch = %+v in generation %d, want %s sent to the relaunched process again", p, h.generation(), task)
	}

	h.must(StreamPromptResult{Claim: testToken, DeliveryID: task, AgentInvoked: true, Status: "completed", Generation: dead})
	if p := h.claim().Pending; p == nil || p.ID != task {
		t.Fatalf("pending after the earlier launch's result = %+v, want %s still owed to the relaunched process", p, task)
	}
}

func TestARealTurnStartConfirmsTheDeliveryInFlight(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)

	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	inFlight := waitFor(t, "the send", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatal(err)
	}
	h.wantState(StateWorking)
	if p := h.pending(); p.ID != inFlight || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the in-flight delivery %s confirmed", p, inFlight)
	}
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if live := h.clock.Live(); live != 0 {
		t.Errorf("%d timers armed after the late acknowledgement of a confirmed delivery", live)
	}
	h.advance(10 * testRPC)
	h.wantBudgets(Budgets{})
	h.wantState(StateWorking)
}

func TestAnAcknowledgementReadAfterItsTurnEndedArmsNoWaitForATurn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	id := testwait.Receive(t, "the send", gated.entered)
	for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	h.wantState(StateIdle)
	if p := h.pending(); p.ID != id || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the turn's end = %+v, want %s still held, confirmed, for the send's answer", p, id)
	}

	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if h.armed(TimerTurn) {
		t.Error("a wait for a turn is armed after the acknowledgement of a task whose turn had ended, want none")
	}
	h.advance(3 * testRPC)
	h.wantBudgets(Budgets{})
	if p := h.pending(); p.ID != id || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the wait for a turn would have run out twice = %+v, want %s unchanged, confirmed", p, id)
	}

	if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true}); err != nil {
		t.Fatal(err)
	}
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	h.wantBudgets(Budgets{})
}

func TestAnAcknowledgementAfterItsResultDoesNotHoldTheTaskAtTurnEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	id := testwait.Receive(t, "the send", gated.entered)
	for _, ev := range []Event{
		StreamTurnStart{Claim: testToken},
		StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true},
	} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	h.wantState(StateWorking)
	if p := h.pending(); p.ID != id || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the result, before the turn ended = %+v, want %s confirmed", p, id)
	}
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the acknowledgement and turn end: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
}

func TestAReplayedTurnStartIsFencedOnItsDeliveryID(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	const stale, current = "outbox:1", "outbox:2"
	h.must(RequestDeliver{Claim: testToken, ID: stale, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	h.must(RequestDeliver{Claim: testToken, ID: current, Task: "the next task"})
	if sent := h.wantPrompts(2)[1]; sent.DeliveryID != current {
		t.Fatalf("sent %+v, want the next task under %s", sent, current)
	}
	h.wantState(StateIdle)

	h.must(StreamTurnStart{Claim: testToken, DeliveryID: stale})
	h.must(StreamTurnStart{Claim: testToken, DeliveryID: stale})

	h.wantState(StateIdle)
	if !h.pending().ConfirmedAt.IsZero() {
		t.Fatal("a replay carrying a retired task's delivery id confirmed the current delivery")
	}
	if lines := h.logs.lines("dropped a stale event", stale); len(lines) != 1 {
		t.Errorf("the stale replay was logged %d times, want once: %v", len(lines), lines)
	}

	h.must(StreamTurnStart{Claim: testToken, DeliveryID: current})
	h.wantState(StateWorking)
	if h.pending().ConfirmedAt.IsZero() {
		t.Error("a replay carrying the current delivery id did not confirm it")
	}
}

func TestALateForeignTurnResendsTheTaskUnlessTheIssueLeftThePhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		ranNoTurn     bool
		holdsAfterRun bool
		prompts       int
	}{
		{name: "the late turn is the prompt's, and its result retires the task", holdsAfterRun: true, prompts: 1},
		{name: "the prompt ran no turn, and the issue is still in the phase the task names", ranNoTurn: true, holdsAfterRun: true, prompts: 2},
		{name: "the prompt ran no turn, and the issue left the phase the task names", ranNoTurn: true, holdsAfterRun: false, prompts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			holds := true
			h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return holds, nil }
			c := queuedClaim()
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
			first := h.wantPrompts(1)[0]

			h.advance(testRPC)
			if kept := h.pending().ID; kept != first.DeliveryID {
				t.Fatalf("pending %s after the bound passed, want the task's own id %s", kept, first.DeliveryID)
			}

			h.must(StreamTurnStart{Claim: testToken})
			h.wantState(StateWorking)
			if h.pending().ConfirmedAt.IsZero() {
				t.Fatal("a turn starting after the bound, with the acknowledged prompt still outstanding, confirmed nothing")
			}
			if run := h.claim().ServingRun(); run != 7 {
				t.Fatalf("during the late turn the claim serves run %d, want the task's 7", run)
			}
			holds = tc.holdsAfterRun

			if !tc.ranNoTurn {
				h.must(StreamTurnEnd{Claim: testToken})
				h.wantPrompts(tc.prompts)
				if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
					t.Fatalf("after the late turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
				}
				if lines := h.logs.lines("dropped a stale event", first.DeliveryID); len(lines) != 0 {
					t.Errorf("the first prompt's result was dropped at the fence: %v", lines)
				}
				return
			}

			h.must(StreamPromptResult{Claim: testToken, DeliveryID: first.DeliveryID})
			if p := h.pending(); !p.ConfirmedAt.IsZero() {
				t.Fatalf("pending after the prompt said it ran no turn = %+v, want the confirmation of a turn that was not its own taken back", p)
			}
			h.wantPrompts(1)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})

			prompts := h.wantPrompts(tc.prompts)
			if tc.holdsAfterRun {
				if resent := prompts[1]; resent.DeliveryID != h.pending().ID || resent.Message != "the task" {
					t.Errorf("re-sent %+v, want the task under the pending id %s", resent, h.pending().ID)
				}
				return
			}
			if h.claim().Pending != nil {
				t.Errorf("the claim still holds %+v after the issue left its phase", h.claim().Pending)
			}
			if _, ok := h.store.delivery(testToken); ok {
				t.Error("the store still holds the delivery after the issue left its phase")
			}
		})
	}
}

func TestTheFirstPromptsResultDecidesTheTaskWhileItsResendIsInFlight(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		invoked bool
		status  int
	}{
		{name: "successful turn", invoked: true},
		{name: "provider error", invoked: true, status: 529},
		{name: "no turn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			first := h.wantPrompts(1)[0].DeliveryID
			h.advance(testRPC)

			gated := newGatedConn()
			h.conns.Register(testToken, gated)
			handle := func(ev Event) {
				t.Helper()
				if err := h.m.Handle(h.ctx, ev); err != nil {
					t.Fatalf("handle %T: %v", ev, err)
				}
			}
			handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}})
			resend := testwait.Receive(t, "the resend", gated.entered)
			if resend != first || h.pending().ID != first {
				t.Fatalf("resend = %s, first = %s, pending = %s; want the resend under the task's own id", resend, first, h.pending().ID)
			}
			if tc.invoked {
				handle(StreamTurnStart{Claim: testToken})
				handle(StreamTurnEnd{Claim: testToken})
				if p := h.pending(); p.ConfirmedAt.IsZero() {
					t.Fatalf("pending after the first prompt's turn ended = %+v, want it confirmed and awaiting the result", p)
				}
				gated.RefusePrompt("the resend was refused")
			}
			result := StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: tc.invoked, HTTPStatus: tc.status}
			if tc.status != 0 {
				result.Error = "overloaded_error"
			}
			handle(result)
			if !tc.invoked {
				h.conns.Register(testToken, h.conn)
			}
			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

			switch {
			case !tc.invoked:
				again := h.wantPrompts(2)[1]
				if p := h.pending(); p.ID != first || p.MarkedBy != again.SendID || p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
					t.Fatalf("pending after the first prompt ran no turn = %+v, want the task %s sent again, acknowledged under send %s and unconfirmed",
						p, first, again.SendID)
				}
				if again.DeliveryID != first {
					t.Fatalf("sent %+v after the resend's moot outcome, want the task again under %s", again, first)
				}
				h.wantBudgets(Budgets{PromptFailures: 1})
			case tc.status != 0:
				if p := h.pending(); p.ID != first || p.SendFailures != 0 || !p.ConfirmedAt.IsZero() || !h.armed(TimerPromptRetry) {
					t.Fatalf("pending after the provider error and resend refusal = %+v, want the task waiting under its id on the retry ladder", p)
				}
			default:
				if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
					t.Fatalf("after the first prompt's success and resend refusal: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
				}
				if _, ok := h.store.delivery(testToken); ok {
					t.Fatal("the store still holds the finished task")
				}
				h.conns.Register(testToken, h.conn)
				h.observe(runtime.Alive)
				h.wantPrompts(1)
				h.wantBudgets(Budgets{})
			}
		})
	}
}

func TestAPromptsNoTurnAnswerTakesBackTheTaskATurnConfirmedWhileItsResendWasInFlight(t *testing.T) {
	t.Parallel()
	const refusal = "the model provider refused the request"
	for _, answer := range []struct {
		name string
		of   func(prompt string) Event
	}{
		{name: "a result that says it ran no turn", of: func(prompt string) Event {
			return StreamPromptResult{Claim: testToken, DeliveryID: prompt, Outcome: runtime.OutcomeNoTurnRun}
		}},
		{name: "a refusal after its acknowledgement", of: func(prompt string) Event {
			return StreamLateRefusal{Claim: testToken, DeliveryID: prompt, Error: refusal}
		}},
	} {
		t.Run(answer.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			gated := newGatedConn()
			h.conns.Register(testToken, gated)
			handle := func(ev Event) {
				t.Helper()
				if err := h.m.Handle(h.ctx, ev); err != nil {
					t.Fatalf("handle %T: %v", ev, err)
				}
			}
			handle(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			task := testwait.Receive(t, "the first send", gated.entered)
			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			h.advance(testRPC)
			handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}})
			if resent := testwait.Receive(t, "the resend", gated.entered); resent != task {
				t.Fatalf("the resend went under %s, want the task's own id %s", resent, task)
			}
			handle(StreamTurnStart{Claim: testToken})
			handle(StreamTurnEnd{Claim: testToken})
			if p := h.pending(); p.ID != task || p.ConfirmedAt.IsZero() {
				t.Fatalf("pending after the turn's end = %+v, want the task %s confirmed, kept for the answer to come", p, task)
			}

			handle(answer.of(task))
			if c := h.claim(); c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || c.ServingGeneration == 7 {
				t.Fatalf("after the prompt's answer: pending %+v serving %d, want the task kept, unconfirmed: no turn of it ran", c.Pending, c.ServingGeneration)
			}

			h.conns.Register(testToken, h.conn)
			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if c := h.claim(); c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || c.ServingGeneration == 7 {
				t.Fatalf("after the resend's outcome: pending %+v serving %d, want the task kept, unconfirmed", c.Pending, c.ServingGeneration)
			}
		})
	}
}

func TestATurnThatStartsAfterTheSendsPromptRanNoTurnIsNotTheTasks(t *testing.T) {
	t.Parallel()
	const refusal = "the model provider refused the request"
	for _, answer := range []struct {
		name    string
		refused runtime.Outcome
		of      func(prompt, why string, o runtime.Outcome) Event
	}{
		{name: "a result that says it ran no turn", refused: runtime.OutcomeNoTurnRun, of: func(prompt, why string, o runtime.Outcome) Event {
			return StreamPromptResult{Claim: testToken, DeliveryID: prompt, Error: why, Outcome: o}
		}},
		{name: "a refusal after its acknowledgement", refused: runtime.OutcomeUnrecognised, of: func(prompt, why string, o runtime.Outcome) Event {
			return StreamLateRefusal{Claim: testToken, DeliveryID: prompt, Error: why, Outcome: o}
		}},
	} {
		t.Run(answer.name+", the agent in no turn, then a death in a turn of another input's", func(t *testing.T) {
			c := queuedClaim()
			c.Generation = 1
			c.EndedWork = EndedWork{At: epoch, Cause: endDisplaced, Generation: 1, Turn: true,
				Background: true, Kinds: []string{"subagent"}, Reported: true}
			h := newHarnessOf(t, c)
			h.reach(StateRegistered)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
				Phase: phase.Implementing, Generation: 7, Entry: 1})
			gated := newGatedConn()
			h.conns.Register(testToken, gated)
			handle := func(ev Event) {
				t.Helper()
				if err := h.m.Handle(h.ctx, ev); err != nil {
					t.Fatalf("handle %T: %v", ev, err)
				}
			}
			handle(RequestReady{Claim: testToken, Generation: h.generation(), Session: session})
			sent := testwait.Receive(t, "the ready's send", gated.entered)
			handle(answer.of(sent, refusal, answer.refused))
			unconfirmed := h.claim().Handshake
			if p := h.pending(); p.ID != sent || !p.ConfirmedAt.IsZero() || !unconfirmed.ConfirmedAt.IsZero() {
				t.Fatalf("after the prompt's answer: pending %+v, handshake %+v, want the task %s taken back under its id, unconfirmed: this test proves nothing", p, unconfirmed, sent)
			}
			h.wantEndedTold(false, "", "once the prompt said it ran no turn")

			handle(StreamTurnStart{Claim: testToken})
			if p := h.pending(); !p.ConfirmedAt.IsZero() {
				t.Errorf("the turn that started after %s's prompt said it ran no turn confirmed %+v, want it taken for another input's", sent, p)
			}
			cutOff := h.generation()
			handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

			for where, got := range map[string]EndedWork{"the machine": h.claim().EndedWork, "the store": h.store.load(h.token).EndedWork} {
				if got.Generation != cutOff || got.Told || !slices.Contains(got.Kinds, "subagent") {
					t.Errorf("%s records the death as %+v, want an untold record of launch %d that joins launch 1's subagent: no prompt told the agent what launch 1 ended", where, got, cutOff)
				}
			}
			h.wantHandshake("after a death in the turn of another input's,", unconfirmed)
		})

		for _, unwritten := range []bool{false, true} {
			name := answer.name + ", Oh My Pi busy, then the turn it named"
			if unwritten {
				name = answer.name + ", Oh My Pi busy and the take-back's write failing, then the turn it named"
			}
			t.Run(name, func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateReady)
				gated := newGatedConn()
				h.conns.Register(testToken, gated)
				handle := func(ev Event) {
					t.Helper()
					if err := h.m.Handle(h.ctx, ev); err != nil {
						t.Fatalf("handle %T: %v", ev, err)
					}
				}
				handle(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
				sent := testwait.Receive(t, "the send", gated.entered)
				if unwritten {
					h.store.fail("PutDelivery", errBoom)
					if err := h.m.Handle(h.ctx, answer.of(sent, busyWords, runtime.OutcomeAgentBusy)); !errors.Is(err, errBoom) {
						t.Fatalf("the busy answer with the delivery's write failing = %v, want %v: this test proves nothing", err, errBoom)
					}
					h.store.fail("PutDelivery", nil)
				} else {
					handle(answer.of(sent, busyWords, runtime.OutcomeAgentBusy))
				}
				taken := h.pending()
				if state := h.state(); state != StateWorking || taken.ID != sent || !taken.ConfirmedAt.IsZero() {
					t.Fatalf("after the busy answer the claim is %s holding %+v, want it recorded working for the turn Oh My Pi named and the task %s taken back unconfirmed: this test proves nothing",
						state, taken, sent)
				}

				handle(StreamTurnStart{Claim: testToken})
				handle(StreamTurnEnd{Claim: testToken})
				if c := h.claim(); c.Pending == nil || c.Pending.ID != taken.ID || !c.Pending.ConfirmedAt.IsZero() || c.ServingGeneration == 7 {
					t.Fatalf("after the end of the turn the busy answer named: pending %+v serving %d, want %s kept, unconfirmed: no prompt carried it into that turn", c.Pending, c.ServingGeneration, taken.ID)
				}

				h.conns.Register(testToken, h.conn)
				gated.release <- struct{}{}
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
				if again := h.wantPrompts(1)[0]; again.DeliveryID != taken.ID {
					t.Fatalf("the send's outcome sent %s, want the task again under %s", again.DeliveryID, taken.ID)
				}
			})
		}
	}
}

func TestANewerTaskTakesTheLateTurnsTaskPlace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0].DeliveryID
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.must(StreamTurnStart{Claim: testToken})

	if err := h.handle(RequestDeliver{Claim: testToken, Task: "the next task", ID: "outbox:2", Generation: 8}); err != nil {
		t.Fatalf("the newer task delivered in the late turn = %v, want it queued (ErrDeliveryPending is %v)", err, errors.Is(err, ErrDeliveryPending))
	}
	if p := h.pending(); p.ID != "outbox:2" || p.Task != "the next task" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the newer task = %+v, want the newer task waiting in the late task's place", p)
	}
	if c := h.claim(); c.ServingGeneration != 7 {
		t.Fatalf("the claim serves run %d after the late task was replaced, want its 7: the late turn took it", c.ServingGeneration)
	}
	h.wantPrompts(2)

	h.must(StreamTurnEnd{Claim: testToken})
	if sent := h.wantPrompts(3)[2]; sent.DeliveryID != "outbox:2" || sent.Message != "the next task" {
		t.Fatalf("sent %+v at the late turn's end, want the newer task", sent)
	}
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: true})
	if p := h.pending(); p.ID != "outbox:2" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the late task's result = %+v, want the newer task untouched", p)
	}
	h.wantPrompts(3)
}

func TestASilentAcknowledgedPromptStillRetiresTheClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	retiring := h.locator()
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	for charged := 1; charged <= 2; charged++ {
		h.advance(testRPC)
		h.wantBudgets(Budgets{PromptFailures: charged})
		h.observe(runtime.Alive)
	}
	sent := h.wantPrompts(3)
	if got := h.outstanding(); !slices.Equal(got, []string{sent[0].DeliveryID}) {
		t.Fatalf("outstanding prompts = %v, want the task's silent prompt %s kept", got, sent[0].DeliveryID)
	}

	h.advance(testRPC)

	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != retiring {
		t.Errorf("suspended %+v, want the pane that took the prompts", suspend.Locator)
	}
	h.wantCalls("Resume", 1)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{PromptRetires: 1})
	if got := h.outstanding(); len(got) != 0 {
		t.Fatalf("outstanding prompts after the retirement = %v, want none: they went with the retired process", got)
	}

	h.relaunched()
	h.wantPrompts(4)
	h.advance(testRPC)
	h.wantBudgets(Budgets{PromptFailures: 1, PromptRetires: 1})
	h.must(StreamTurnStart{Claim: testToken})
	if p := h.pending(); p.ConfirmedAt.IsZero() {
		t.Fatalf("pending in the late turn = %+v, want it confirmed by the outstanding prompt's turn", p)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the late turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
}

func TestAForeignTurnDoesNotConfirmADeliveryNeverSent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.conns.Remove(testToken)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})

	h.must(StreamTurnStart{Claim: testToken})

	h.wantState(StateWorking)
	if !h.pending().ConfirmedAt.IsZero() {
		t.Fatal("a turn confirmed a delivery that was never sent")
	}
	h.conns.Register(testToken, h.conn)
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
	if sent := h.wantPrompts(1)[0]; sent.DeliveryID != h.pending().ID {
		t.Errorf("sent %+v at the turn's end, want the queued delivery", sent)
	}
}

func TestADeliveryDuringAForeignTurnIsSentWhenTheTurnEnds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)

	h.must(RequestDeliver{Claim: testToken, Task: "after this turn"})
	h.wantPrompts(0)

	h.must(StreamTurnEnd{Claim: testToken})
	if sent := h.wantPrompts(1)[0]; sent.Message != "after this turn" {
		t.Errorf("sent %+v, want the task queued during the turn", sent)
	}
}

func TestALateRefusalUnderAConfirmingTurnReversesOnlyTheDelivery(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	refused := h.wantPrompts(1)[0].DeliveryID
	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)

	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: refused, Error: "agent busy"})

	h.wantState(StateWorking)
	h.wantBudgets(Budgets{})
	p := h.pending()
	if p.ID != refused || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the delivery %s unconfirmed under its id", p, refused)
	}
	if stored, _ := h.store.delivery(testToken); stored.ID != p.ID || !stored.ConfirmedAt.IsZero() {
		t.Errorf("stored delivery %+v, want the reversal persisted", stored)
	}
	h.wantPrompts(1)

	h.must(StreamTurnEnd{Claim: testToken})

	h.wantState(StateIdle)
	if sent := h.wantPrompts(2)[1]; sent.DeliveryID != refused || sent.Message != "the task" {
		t.Errorf("sent %+v after the turn, want the task under its id %s", sent, refused)
	}
}

func TestALateRefusalCancelsTheRefusedPromptsTurnTimer(t *testing.T) {
	t.Parallel()
	for _, state := range prompted {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			base := len(h.prompts())
			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			refused := h.wantPrompts(base + 1)[base].DeliveryID
			h.conn.SetStreaming(true)
			h.advance(time.Second)

			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: refused, Error: "agent busy"})

			h.wantState(StateWorking)
			h.wantBudgets(Budgets{})
			if kept := h.pending().ID; kept != refused {
				t.Fatalf("pending %s after the late refusal, want the task's own id %s", kept, refused)
			}
			h.advance(testRPC)
			h.wantBudgets(Budgets{})
			if prompts := h.prompts(); len(prompts) != base+1 {
				t.Fatalf("prompts sent = %d, want the refused one alone: the turn the agent is in sends the task at its end", len(prompts))
			}
			if p := h.pending(); p.ID != refused || !p.ConfirmedAt.IsZero() {
				t.Fatalf("pending = %+v, want the task waiting unconfirmed under its id %s", p, refused)
			}

			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamTurnEnd{Claim: testToken})
			if sent := h.wantPrompts(base + 2)[base+1]; sent.DeliveryID != refused {
				t.Fatalf("sent %+v at the turn's end, want the task under its id %s", sent, refused)
			}
		})
	}
}

func TestALateRefusalIsTheAgentsTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		working bool
		refusal string
		outcome runtime.Outcome
	}{
		{name: "Oh My Pi's own answer says so", refusal: busyWords, outcome: runtime.OutcomeAgentBusy},
		{name: "the stream saw the turn start", working: true, refusal: "the model provider refused the request", outcome: runtime.OutcomePromptRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			refused := h.wantPrompts(1)[0].DeliveryID
			if tc.working {
				h.must(StreamTurnStart{Claim: testToken})
			}

			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: refused, Error: tc.refusal, Outcome: tc.outcome})

			h.wantBudgets(Budgets{})
			kept := h.pending()
			if kept.ID != refused || !kept.ConfirmedAt.IsZero() {
				t.Fatalf("pending after the refusal = %+v, want the task %s kept, unconfirmed, under its id", kept, refused)
			}
			h.wantPrompts(1)
		})
	}
}

func TestALateRefusalForAnotherDeliveryIsDroppedAndLoggedOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	held := h.pending().ID

	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: "delivery-elsewhere", Error: "busy"})
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: "delivery-elsewhere", Error: "busy"})

	h.wantBudgets(Budgets{})
	if h.pending().ID != held {
		t.Errorf("pending %s, want %s untouched", h.pending().ID, held)
	}
	if lines := h.logs.lines("dropped a stale event", "delivery-elsewhere"); len(lines) != 1 {
		t.Errorf("logged %d times, want once: %v", len(lines), lines)
	}
}

func TestAFailedSendAfterAConfirmingTurnTakesTheConfirmationBack(t *testing.T) {
	t.Parallel()
	for _, failure := range []struct {
		name    string
		script  func(*gatedConn)
		charged Budgets
	}{
		{"refused", func(g *gatedConn) { g.RefusePrompt("the model provider refused the request") }, Budgets{}},
		{"transport", func(g *gatedConn) { g.FailPrompt(errBoom) }, Budgets{}},
	} {
		t.Run(failure.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			gated := newGatedConn()
			failure.script(gated)
			h.conns.Register(testToken, gated)
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
				t.Fatal(err)
			}
			id := waitFor(t, "the send", gated.entered)
			if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
				t.Fatal(err)
			}
			h.wantState(StateWorking)

			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

			h.wantState(StateWorking)
			h.wantBudgets(failure.charged)
			if p := h.pending(); p.ID != id || !p.ConfirmedAt.IsZero() {
				t.Fatalf("pending %+v, want %s unconfirmed", p, id)
			}
			gated.FailPrompt(nil)
			gated.release <- struct{}{}
			h.must(StreamTurnEnd{Claim: testToken})
			if prompts := gated.Prompts(); len(prompts) != 2 || prompts[1].DeliveryID != id {
				t.Errorf("prompts %+v, want the delivery sent again under its own id after the turn", prompts)
			}
			h.wantBudgets(failure.charged)
		})
	}
}

func TestAForeignTurnThatEndsBeforeItsSendFailsRetiresNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	gated.FailPrompt(errBoom)
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	id := waitFor(t, "the send", gated.entered)
	for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	if p := h.claim().Pending; p == nil || p.ID != id {
		t.Fatalf("the claim holds %+v after the foreign turn's end, want %s kept while its send is in flight", p, id)
	}

	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if p := h.pending(); p.ID != id || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v after the send failed, want %s unconfirmed and owed", p, id)
	}
}

func TestASuspensionWhileTheSendIsInFlightKeepsTheTaskOwed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	id := waitFor(t, "the send", gated.entered)
	for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}

	if err := h.m.Handle(h.ctx, RequestSuspend{Claim: testToken, By: SuspendedByOperator}); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	h.wantState(StateSuspended)
	if p := h.claim().Pending; p == nil || p.ID != id || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the suspension the claim holds %+v, want %s owed and unconfirmed", p, id)
	}
	if stored := h.store.load(h.token).Pending; stored == nil || stored.ID != id || !stored.ConfirmedAt.IsZero() {
		t.Fatalf("the store holds %+v after the suspension, want %s owed and unconfirmed", stored, id)
	}
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
}

func TestASuspensionsTakeBackOfAConfirmationIsOneWriteWithTheClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the send", gated.entered)
	for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	h.store.fail("PutDelivery", errBoom)

	_ = h.m.Handle(h.ctx, RequestSuspend{Claim: testToken, By: SuspendedByOperator})

	wantNoSuspendedConfirmed := func(after string) {
		t.Helper()
		stored := h.store.load(h.token)
		if stored.State == StateSuspended && stored.Pending != nil && !stored.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("after %s the store holds the claim suspended beside %+v, a delivery still confirmed: the take-back was not written with the claim", after, stored.Pending)
		}
	}
	wantNoSuspendedConfirmed("the suspension")

	const round = "pod:test-round"
	h.m.mu.Lock()
	h.m.claim.UpdateRound = round
	h.m.mu.Unlock()
	_, _ = h.m.PodUpdateTold(h.ctx, round)
	wantNoSuspendedConfirmed("the round's told mark")
	h.store.fail("PutDelivery", nil)
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
}

func TestAPromptsResultEndsTheDoubtItsSendInFlightLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	id := waitFor(t, "the send", gated.entered)
	for _, ev := range []Event{
		StreamTurnStart{Claim: testToken},
		StreamTurnEnd{Claim: testToken},
		StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true},
	} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}

	if err := h.m.Handle(h.ctx, RequestSuspend{Claim: testToken, By: SuspendedByOperator}); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("after the suspension the claim holds %+v, want nothing: the task's prompt ran", p)
	}
	if prompts := gated.Prompts(); len(prompts) != 1 {
		t.Fatalf("the task was prompted %d times, %+v, want once", len(prompts), prompts)
	}
}

func TestARanTaskResultEndsDoubtOfAnotherSend(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	h.m.claim.Pending = &Delivery{ID: "task", ConfirmedAt: h.clock.Now()}
	h.m.send = &sending{id: "another"}
	h.m.ranTask = "task"
	if h.m.confirmationInDoubt() {
		t.Fatal("a successful result of task ended no doubt of another unanswered send")
	}
	h.m.ranTask = ""
	if !h.m.confirmationInDoubt() {
		t.Fatal("without the successful result of task, another unanswered send leaves the confirmation in doubt")
	}
}

func TestAnEarlierPromptsResultEndsTheDoubtALaterSendLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	first := waitFor(t, "the first send", gated.entered)
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.advance(2 * testRPC)
	if p := h.pending(); p.ID != first {
		t.Fatalf("the task went back as %s, want its own id %s", p.ID, first)
	}
	gated.FailPrompt(errBoom)
	if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
		t.Fatalf("observe: %v", err)
	}
	second := waitFor(t, "the sweep's send of the task", gated.entered)

	for _, ev := range []Event{
		StreamTurnStart{Claim: testToken},
		StreamTurnEnd{Claim: testToken},
		StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: true},
	} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the first prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}

	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("after the send of %s failed the claim holds %+v, want nothing: the task's turn ran", second, p)
	}
}

func TestAnEarlierPromptsErrorEndsNoDoubtALaterSendLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	first := waitFor(t, "the first send", gated.entered)
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.advance(2 * testRPC)
	if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
		t.Fatalf("observe: %v", err)
	}
	second := waitFor(t, "the sweep's send of the task", gated.entered)

	for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	h.store.fail("PutDelivery", errBoom)
	_ = h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529})
	h.store.fail("PutDelivery", nil)
	if p := h.pending(); p.ID != second || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the errored result the claim holds %+v, want %s owed and unconfirmed", p, second)
	}

	for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	if p := h.claim().Pending; p == nil || p.ID != second || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the Envoy turn the claim holds %+v, want %s owed and unconfirmed: the turn confirms nothing", p, second)
	}

	gated.release <- struct{}{}
	resend := waitFor(t, "the re-send of the task under the same id", gated.entered)
	if resend != second {
		t.Fatalf("the re-send id is %s, want %s", resend, second)
	}
	gated.FailPrompt(nil)
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if p := h.claim().Pending; p == nil || p.ID != second || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the re-send's acknowledgement the claim holds %+v, want %s owed and unconfirmed", p, second)
	}
}

type sendGate struct {
	armed   atomic.Bool
	passing atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (g *sendGate) hold() { g.holdAfter(0) }

func (g *sendGate) holdAfter(n int32) {
	g.passing.Store(n)
	g.armed.Store(true)
}

func (g *sendGate) open() { g.armed.Store(false) }

func (g *sendGate) worker(ctx context.Context) context.Context {
	if g.armed.Load() && g.passing.Add(-1) >= 0 {
		return ctx
	}
	if g.armed.CompareAndSwap(true, false) {
		g.entered <- struct{}{}
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (g *sendGate) waitHeld(t *testing.T, what string) {
	t.Helper()
	testwait.ReceiveWithin(t, helperWait(t), what, what+" never reached the gate", g.entered)
}

func sendGatedReady(t *testing.T) (*harness, *sendGate, func(Event)) {
	t.Helper()
	h := newBareHarness(t)
	gate := &sendGate{entered: make(chan struct{}, 1), release: make(chan struct{}, 1)}
	h.deps.Worker = gate.worker
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	handle := func(ev Event) {
		t.Helper()
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	return h, gate, handle
}

func lateUnansweredTurn(t *testing.T, h *harness, gate *sendGate, handle func(Event)) string {
	t.Helper()
	h.conn.FailPrompt(unansweredPrompt)
	handle(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	id := h.wantPrompts(1)[0].DeliveryID
	if lines := h.logs.lines("the prompt was lost to the transport", id); len(lines) != 1 {
		t.Fatalf("lines of the lost prompt = %v, want one", lines)
	}
	h.conn.FailPrompt(nil)

	handle(StreamTurnStart{Claim: testToken})
	if p := h.pending(); p.ID != id || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending in the late turn = %+v, want %s confirmed: the turn is its unanswered prompt's", p, id)
	}
	if lines := h.logs.lines(AwaitsResultLine, id, "unanswered prompt"); len(lines) != 1 {
		t.Fatalf("lines of the confirmation in doubt = %v, want one naming the unanswered prompt", lines)
	}
	gate.hold()
	handle(StreamTurnEnd{Claim: testToken})
	h.m.mu.Lock()
	resent := h.m.send != nil
	h.m.mu.Unlock()
	if resent {
		t.Fatal("the turn's end sent the task again, before its prompt's result")
	}
	gate.open()
	return id
}

func TestAnUnansweredPromptsLateTurnHoldsItsTaskUntilItsResult(t *testing.T) {
	t.Parallel()
	h, gate, handle := sendGatedReady(t)
	id := lateUnansweredTurn(t, h, gate, handle)
	handle(StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if prompts := h.prompts(); len(prompts) != 1 {
		t.Fatalf("the task was prompted %d times, %+v, want once", len(prompts), prompts)
	}
}

func resendAfterALateTurn(t *testing.T, h *harness, gate *sendGate, handle func(Event)) string {
	t.Helper()
	id := lateUnansweredTurn(t, h, gate, handle)
	h.m.mu.Lock()
	arm, ok := h.m.timers[TimerRestoredResult]
	h.m.mu.Unlock()
	if !ok {
		t.Fatal("the turn's end armed no wait for the unanswered prompt's result")
	}
	gate.holdAfter(1)
	h.clock.Advance(arm.due.Sub(h.clock.Now()))
	gate.waitHeld(t, "the result timer's resend")
	return id
}

func resendAfterTheTurnWaitRanOut(t *testing.T, h *harness, gate *sendGate, handle func(Event)) string {
	t.Helper()
	handle(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	first := h.wantPrompts(1)[0].DeliveryID
	h.advance(testRPC)
	if p := h.pending(); p.ID != first {
		t.Fatalf("the task went back as %s, want its own id %s", p.ID, first)
	}
	gate.hold()
	handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}})
	gate.waitHeld(t, "the sweep's send")
	return first
}

func TestAResultThatConfirmsTheTaskWhileItsResendIsOnItsWayLeavesThatPromptUnsent(t *testing.T) {
	t.Parallel()
	h, gate, handle := sendGatedReady(t)
	facts := workerFacts(h)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.m.deps.WorkerEvent = h.deps.WorkerEvent

	id := resendAfterALateTurn(t, h, gate, handle)
	handle(StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the first prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}

	gate.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if prompts := h.prompts(); len(prompts) != 1 {
		t.Fatalf("the task was prompted %d times, %+v, want once: a prompt went out after the result confirmed the task and retired it", len(prompts), prompts)
	}
	var laneSends []string
	for _, event := range facts() {
		if event.Kind == workerevent.Prompt {
			laneSends = append(laneSends, event.Send)
		}
	}
	if sent := h.prompts()[0].SendID; !slices.Equal(laneSends, []string{sent}) {
		t.Fatalf("the worker lane recorded prompts of sends %v, want only %s: the second send wrote no prompt", laneSends, sent)
	}
	if c := h.claim(); c.Pending != nil {
		t.Fatalf("after the second send's outcome the claim holds %+v, want nothing", c.Pending)
	}
}

func TestAnEarlierPromptsResultWhileTheResendIsOnItsWayLeavesThatPromptUnsent(t *testing.T) {
	t.Parallel()
	h, gate, handle := sendGatedReady(t)

	first := resendAfterTheTurnWaitRanOut(t, h, gate, handle)
	handle(StreamTurnStart{Claim: testToken})
	handle(StreamTurnEnd{Claim: testToken})
	handle(StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: true})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the first prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}

	gate.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if prompts := h.prompts(); len(prompts) != 1 {
		t.Fatalf("the task was prompted %d times, %+v, want once: the resend's prompt went out after the first prompt's result retired the task", len(prompts), prompts)
	}
}

func heldLaneWrite(h *harness, failed error) (events func() []workerevent.Event, held <-chan string, release func()) {
	var mu sync.Mutex
	var got []workerevent.Event
	var prompts int
	resend, released := make(chan string, 1), make(chan struct{})
	testwait.Returns(h.t, "the machine's decisions in flight to end", h.m.Wait)
	h.m.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
		mu.Lock()
		got = append(got, event)
		if event.Kind == workerevent.Prompt {
			prompts++
		}
		holds := event.Kind == workerevent.Prompt && prompts == 2
		mu.Unlock()
		if !holds {
			return nil
		}
		resend <- event.Send
		<-released
		return failed
	}
	return func() []workerevent.Event {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}, resend, func() { close(released) }
}

func TestAnAnswerDuringTheLanesWriteOfTheResendLeavesItsPromptUnsent(t *testing.T) {
	t.Parallel()
	for _, road := range []struct {
		name   string
		resend func(t *testing.T, h *harness, gate *sendGate, handle func(Event)) string
		answer func(handle func(Event), first string)
	}{
		{name: "after a late turn", resend: resendAfterALateTurn, answer: func(handle func(Event), first string) {
			handle(StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: true})
		}},
		{name: "after the turn's wait ran out", resend: resendAfterTheTurnWaitRanOut, answer: func(handle func(Event), first string) {
			handle(StreamTurnStart{Claim: testToken})
			handle(StreamTurnEnd{Claim: testToken})
			handle(StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: true})
		}},
	} {
		t.Run(road.name, func(t *testing.T) {
			t.Parallel()
			h, gate, handle := sendGatedReady(t)
			events, held, release := heldLaneWrite(h, nil)

			first := road.resend(t, h, gate, handle)
			gate.release <- struct{}{}
			resend := waitFor(t, "the resend's lane write", held)
			road.answer(handle, first)
			if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
				t.Fatalf("after the first prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
			}
			release()
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if prompts := h.prompts(); len(prompts) != 1 {
				t.Fatalf("the task was prompted %d times, %+v, want once: the resend's prompt went out after the result retired the task during its lane write", len(prompts), prompts)
			}
			lane := events()
			if reading := sendReading(lane, resend); reading != readNotDelivered {
				t.Fatalf("the resend reads %q on the lane (%v), want %q: its prompt was recorded and never written", reading, factsOf(lane, resend), readNotDelivered)
			}
		})
	}
}

func rebuildOverARefusedMark(t *testing.T, h *harness, handle func(Event), first string) Delivery {
	t.Helper()
	handle(StreamTurnStart{Claim: testToken})
	handle(StreamTurnEnd{Claim: testToken})
	h.store.fail("MarkDeliveryRan", checkRefusal())
	_ = h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: true})
	h.store.fail("MarkDeliveryRan", nil)
	if lines := h.logs.lines(RereadLine); len(lines) != 1 {
		t.Fatalf("lines of the read after the refused write = %v, want one", lines)
	}
	rebuilt := h.pending()
	if rebuilt.ID != first || rebuilt.ConfirmedAt.IsZero() || rebuilt.Ran {
		t.Fatalf("after the rebuild the claim holds %+v, want the task under its id %s, confirmed with no result", rebuilt, first)
	}
	return rebuilt
}

func wantAsTheRebuildLeftIt(t *testing.T, h *harness, rebuilt Delivery) {
	t.Helper()
	if prompts := h.prompts(); len(prompts) != 1 {
		t.Fatalf("the task was prompted %d times, %+v, want once", len(prompts), prompts)
	}
	p := h.pending()
	if p.SendFailures != 0 {
		t.Fatalf("the task records %d send failures, the last %q, want none: the send wrote no prompt", p.SendFailures, p.LastSendError)
	}
	if p.ID != rebuilt.ID || !p.ConfirmedAt.Equal(rebuilt.ConfirmedAt) {
		t.Fatalf("after the send's outcome the claim holds %+v, want %s confirmed at %v as the rebuild left it", p, rebuilt.ID, rebuilt.ConfirmedAt)
	}
}

var laneWriteRefused = errors.New("the store could not take the prompt")

func wantLaneWriteLogged(t *testing.T, h *harness) {
	t.Helper()
	var refused []loggedRecord
	for _, r := range h.records.of(workerEventWriteLine) {
		kind, _ := r.attr("kind")
		failure, _ := r.attr("error")
		if kind.String() == string(workerevent.Prompt) && strings.Contains(failure.String(), laneWriteRefused.Error()) {
			refused = append(refused, r)
		}
	}
	if len(refused) != 1 || refused[0].level != slog.LevelError {
		t.Fatalf("lines of the refused lane write = %+v, want one at Error naming the store's error", refused)
	}
}

func TestAnAnswerDuringAFailedLaneWriteLeavesTheForgottenResendUnsent(t *testing.T) {
	t.Parallel()
	h, gate, handle := sendGatedReady(t)
	_, held, release := heldLaneWrite(h, laneWriteRefused)

	first := resendAfterTheTurnWaitRanOut(t, h, gate, handle)
	gate.release <- struct{}{}
	waitFor(t, "the resend's lane write", held)
	rebuilt := rebuildOverARefusedMark(t, h, handle, first)

	release()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	wantAsTheRebuildLeftIt(t, h, rebuilt)
	wantLaneWriteLogged(t, h)
}

func TestAFailedLaneWriteOfAPromptIsLoggedWhateverAnswersItsSend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		afterTheAsk bool
	}{
		{name: "an answer during the write"},
		{name: "an answer after the send's last ask", afterTheAsk: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, gate, handle := sendGatedReady(t)
			_, held, release := heldLaneWrite(h, laneWriteRefused)
			first := resendAfterTheTurnWaitRanOut(t, h, gate, handle)
			answer := func() error {
				for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken},
					StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: true}} {
					if err := h.m.Handle(h.ctx, ev); err != nil {
						return err
					}
				}
				return nil
			}

			gate.release <- struct{}{}
			waitFor(t, "the resend's lane write", held)
			var answered error
			if tc.afterTheAsk {
				var once sync.Once
				h.m.sendAsked = func() { once.Do(func() { answered = answer() }) }
			} else {
				answered = answer()
			}
			release()
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if answered != nil {
				t.Fatalf("the answer of the task: %v", answered)
			}
			if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
				t.Fatalf("after the first prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
			}
			if prompts := h.prompts(); len(prompts) != 1 {
				t.Fatalf("the task was prompted %d times, %+v, want once: the resend's lane write failed", len(prompts), prompts)
			}
			asked := h.logs.lines("an answer of the task reached its send before the prompt was written")
			if read := len(asked) == 1; read == tc.afterTheAsk {
				t.Fatalf("lines of the send's ask reading an answer = %v; want one only for an answer during the write", asked)
			}
			wantLaneWriteLogged(t, h)
		})
	}
}

func TestASendAnAnswerMadeMootIsNoTransportLossAfterARefusedWriteForgetsIt(t *testing.T) {
	t.Parallel()
	h, gate, handle := sendGatedReady(t)

	first := resendAfterTheTurnWaitRanOut(t, h, gate, handle)
	rebuilt := rebuildOverARefusedMark(t, h, handle, first)

	gate.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if lines := h.logs.lines("the prompt was lost to the transport"); len(lines) != 0 {
		t.Fatalf("lines of a lost prompt = %v, want none: the send wrote no prompt", lines)
	}
	wantAsTheRebuildLeftIt(t, h, rebuilt)
}

func TestAForgottenSendOutcomeDoesNotEndANewerSendOfTheSameTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	id, generation := h.pending().ID, h.generation()
	for _, tc := range []struct {
		name string
		make func(*sending) Event
	}{
		{name: "unsent refusal", make: func(send *sending) Event {
			return PromptRefused{Claim: testToken, Generation: generation, DeliveryID: id, Err: errSendAnswered, send: send}
		}},
		{name: "acknowledgement", make: func(send *sending) Event {
			return PromptAcked{Claim: testToken, Generation: generation, DeliveryID: id, send: send}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := &sending{id: id, generation: generation}
			current := &sending{id: id, generation: generation}
			h.m.mu.Lock()
			h.m.send = current
			pass, err := h.m.fence(h.ctx, tc.make(old))
			kept := h.m.send == current
			h.m.send = nil
			h.m.mu.Unlock()
			if err != nil || pass || !kept {
				t.Fatalf("old outcome: pass %t, error %v, newer send kept %t; want it dropped and the newer send kept", pass, err, kept)
			}
		})
	}
}

func TestAForgottenSendsRefusalAfterANewerAcknowledgement(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, rebuild bool) {
		h, firstPrompt, id := heldInDoubt(t)
		wantWindowAnswer(t, "the first turn's end", h.m.Handle(h.ctx, StreamTurnEnd{Claim: h.token}))
		wantStillInDoubt(h, id, "the first turn's end")

		second := gateConn(h)
		h.clock.Advance(pastTheWindowsBound)
		if got := waitFor(t, "the replacement send", second.entered); got != id {
			t.Fatalf("replacement send = %s, want the original delivery %s", got, id)
		}
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
			t.Fatalf("the replacement send's turn start: %v", err)
		}
		second.release <- struct{}{}

		done := make(chan struct{})
		go func() {
			h.m.mu.Lock()
			for h.m.goroutines > 1 {
				h.m.idle.Wait()
			}
			h.m.mu.Unlock()
			close(done)
		}()
		testwait.ReceiveWithin(t, helperWait(t), "the replacement send's outcome", "the replacement send did not finish", done)
		if prompts := h.wantPrompts(1); prompts[0].DeliveryID != id {
			t.Fatalf("replacement prompt = %+v, want delivery %s", prompts[0], id)
		}
		if got := h.outstanding(); !slices.Equal(got, []string{id}) {
			t.Fatalf("before the old send answers, outstanding = %v, want acknowledged replacement %s", got, id)
		}
		if rebuild {
			store := h.deps.Store.(*refusingStore)
			store.refuseCalls("PutClaim")
			err := h.m.Handle(h.ctx, RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
			store.refuseWhere(nil)
			if !errors.Is(err, store.err) {
				t.Fatalf("second ready answered %v, want the store's refusal", err)
			}
			if lines := h.records.of(RereadLine); len(lines) != 2 {
				t.Fatalf("refused-write rereads = %d, want two", len(lines))
			}
			wantStoredConfirmed(h, id)
			if got := h.outstanding(); len(got) != 0 {
				t.Fatalf("after the second rebuild, outstanding = %v, want the rebuilt machine to forget it", got)
			}
		}
		wantWindowAnswer(t, "the replacement send's turn end", h.m.Handle(h.ctx, StreamTurnEnd{Claim: h.token}))
		h.wantState(StateIdle)
		before := h.pending()
		if before.ID != id || before.ConfirmedAt.IsZero() || before.SendFailures != 0 {
			t.Fatalf("before the old refusal, pending = %+v, want %s confirmed with no send failures", before, id)
		}
		budgets := h.budgets()
		if budgets.PromptFailures != 0 {
			t.Fatalf("before the old refusal, prompt budget = %+v, want no prompt failures", budgets)
		}

		h.conn.FailPrompt(outcomeRefusal(runtime.OutcomePromptRefused))
		firstPrompt.answer <- nil
		h.settle(h.m)
		if prompts := h.wantPrompts(2); prompts[1].DeliveryID != id {
			t.Fatalf("forgotten prompt = %+v, want delivery %s", prompts[1], id)
		}
		after := h.pending()
		if after.ID != id || !after.ConfirmedAt.Equal(before.ConfirmedAt) {
			t.Errorf("after the old refusal, pending = %+v, want %s with confirmation %v", after, id, before.ConfirmedAt)
		}
		if after.SendFailures != before.SendFailures {
			t.Errorf("after the old refusal, SendFailures = %d, want %d", after.SendFailures, before.SendFailures)
		}
		if got := h.budgets(); got != budgets {
			t.Errorf("after the old refusal, budgets = %+v, want %+v", got, budgets)
		}
		if !rebuild {
			if got := h.outstanding(); !slices.Equal(got, []string{id}) {
				t.Errorf("after the old refusal, outstanding = %v, want replacement %s", got, id)
			}
		}
	}
	t.Run("newer send acknowledged", func(t *testing.T) { run(t, false) })
	t.Run("rebuild after newer send acknowledged", func(t *testing.T) { run(t, true) })

	t.Run("no replacement", func(t *testing.T) {
		h, firstPrompt, id := heldInDoubt(t)
		wantWindowAnswer(t, "the first turn's end", h.m.Handle(h.ctx, StreamTurnEnd{Claim: h.token}))
		wantStillInDoubt(h, id, "the first turn's end")
		h.conn.FailPrompt(outcomeRefusal(runtime.OutcomePromptRefused))
		firstPrompt.answer <- nil
		h.settle(h.m)

		if prompts := h.wantPrompts(1); prompts[0].DeliveryID != id {
			t.Fatalf("forgotten prompt = %+v, want delivery %s", prompts[0], id)
		}
		if p := h.pending(); p.ID != id || !p.ConfirmedAt.IsZero() || p.SendFailures != 1 {
			t.Fatalf("after the only send's refusal, pending = %+v, want %s unconfirmed with one send failure", p, id)
		}
		if got := h.budgets(); got.PromptFailures != 1 {
			t.Fatalf("after the only send's refusal, budgets = %+v, want one prompt failure", got)
		}
	})
}

func TestARetryWhoseTakeBackWriteFailedKeepsItsID(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)
	first := h.pending().ID
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.store.fail("PutDelivery", errBoom)
	_ = h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: first, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529})
	h.store.fail("PutDelivery", nil)
	if p := h.pending(); p.ID != first {
		t.Fatalf("after the take-back's write failed the claim holds %+v, want %s", p, first)
	}
	h.wantPrompts(1)
	if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
		t.Fatalf("observe: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	prompts := h.wantPrompts(2)
	if prompts[1].DeliveryID != first {
		t.Fatalf("the retry went under %s, want the task's id %s", prompts[1].DeliveryID, first)
	}
	if p := h.pending(); p.ID != first || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want %s owed and unconfirmed", p, first)
	}
}

func TestPromptOutcomesAndTimersForAStaleDeliveryAreDropped(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	held := h.pending()

	for _, ev := range []Event{
		PromptAcked{Claim: testToken, Generation: 1, DeliveryID: "delivery-elsewhere"},
		PromptRefused{Claim: testToken, Generation: 1, DeliveryID: "delivery-elsewhere", Err: errBoom},
		PromptAcked{Claim: testToken, Generation: 0, DeliveryID: held.ID},
		Timer{Claim: testToken, Kind: TimerTurn, Generation: 1, Seq: 9999, DeliveryID: held.ID},
	} {
		h.must(ev)
	}

	h.wantBudgets(Budgets{})
	h.wantState(StateReady)
	if p := h.pending(); p.ID != held.ID || !p.DeliveredAt.Equal(held.DeliveredAt) {
		t.Errorf("pending %+v, want %+v untouched", p, held)
	}
	if lines := h.logs.lines("dropped a stale event"); len(lines) != 4 {
		t.Errorf("logged %d stale events, want 4: %v", len(lines), lines)
	}
}

func TestAConfirmedDeliveryLeftBehindByACrashIsRetiredBeforeTheNextTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(StreamTurnEnd{Claim: testToken}); !errors.Is(err, errBoom) {
		t.Fatalf("turn end over a failing retirement returned %v, want the store's error", err)
	}
	if stored := h.store.load(testToken); stored.State != StateIdle || stored.Pending == nil || stored.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("stored %+v, want an idle claim still holding its confirmed delivery", stored)
	}
	h.store.fail("RetireDelivery", nil)
	h.restart()

	h.must(RequestDeliver{Claim: testToken, Task: "the next task"})

	if sent := h.wantPrompts(2)[1]; sent.Message != "the next task" {
		t.Errorf("sent %+v, want the next task", sent)
	}
}

func TestAHelloDuringAFailingSendTriggersTheResend(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	gated.FailPrompt(errBoom)
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	id := waitFor(t, "the send", gated.entered)
	if err := h.m.Handle(h.ctx, StreamHello{Claim: testToken, Generation: h.generation()}); err != nil {
		t.Fatal(err)
	}

	gated.release <- struct{}{}
	resent := waitFor(t, "the re-send", gated.entered)
	gated.FailPrompt(nil)
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if resent != id || len(gated.Prompts()) != 2 {
		t.Fatalf("re-sent %s after prompts %+v, want the delivery sent again under its own id %s", resent, gated.Prompts(), id)
	}
	h.wantBudgets(Budgets{})
}

func TestAfterARestartATurnThatEndedMeanwhileIsEnded(t *testing.T) {
	t.Parallel()
	ended := func(t *testing.T) (*harness, string) {
		t.Helper()
		h := newHarness(t)
		h.reach(StateWorking)
		task := h.pending().ID
		wantStoredConfirmed(h, task)
		h.restart()

		h.connect()

		h.wantState(StateIdle)
		if p := h.claim().Pending; p == nil || p.ID != task {
			t.Fatalf("pending %+v after the hello ended the turn, want %s held for its result", p, task)
		}
		return h, task
	}

	t.Run("the replayed result retires the task", func(t *testing.T) {
		h, task := ended(t)
		h.mustQuiet(StreamPromptResult{Claim: testToken, DeliveryID: task, AgentInvoked: true})
		if p := h.claim().Pending; p != nil {
			t.Errorf("pending %+v, want the finished turn's delivery retired at its result", p)
		}
		h.advance(pastARestartsBound)
		h.wantPrompts(1)
	})

	t.Run("with no result the task goes out after the bound", func(t *testing.T) {
		h, task := ended(t)
		h.advance(pastARestartsBound)
		if deliveryRetired(h, task) {
			t.Fatalf("delivery writes %v, want %s never retired: no result of it came", h.store.deliveryLog(), task)
		}
		sent := h.wantPrompts(2)[1]
		if p := h.pending(); sent.DeliveryID != task || p.ID != task {
			t.Errorf("sent %+v with %s pending, want the task %s sent again under its id", sent, p.ID, task)
		}
		if stored, ok := h.store.delivery(testToken); !ok || stored.ID != sent.DeliveryID {
			t.Errorf("stored delivery %+v (held %t), want the task stored under %s", stored, ok, sent.DeliveryID)
		}
	})
}

func TestAfterARestartATurnStillRunningStaysWorking(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.restart()
	h.conn.SetStreaming(true)

	h.connect()

	h.wantState(StateWorking)
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
}

func TestRepeatOutboxDeliveryDoesNotQueueTheTaskTwice(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:42"})
	first := h.pending()
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:42"})

	if pending := h.pending(); pending.ID != "outbox:42" || pending.ID != first.ID {
		t.Fatalf("pending delivery = %#v, want the original outbox delivery", pending)
	}
	if prompts := h.wantPrompts(1); prompts[0].DeliveryID != "outbox:42" {
		t.Fatalf("prompt = %#v, want outbox delivery id", prompts[0])
	}
}

func TestDroppingATaskForItsPhaseAlsoDropsTheQuestionARestartLeft(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	restored.Pending.Phase = phase.Implementing
	h := newHarnessOf(t, restored)
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.conns.Register(testToken, h.conn)
	h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
	h.start(restored)

	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})
	if p := h.m.Claim().Pending; p != nil {
		t.Fatalf("the finished phase's task is still pending as %+v", p)
	}

	h.conn.SetStreaming(true)
	h.must(RequestDeliver{Claim: testToken, Task: "look at the tree"})

	sent := h.wantPrompts(1)
	if sent[0].Message != "look at the tree" {
		t.Errorf("prompt = %+v, want the operator's task", sent[0])
	}
	if p := h.m.Claim().Pending; p == nil || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending = %+v, want the operator's task unconfirmed: the agent's own turn is not its delivery's", p)
	}
}

func TestDroppingATaskAsksWhetherTheAgentIsStillInATurn(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	restored.Pending.Phase = phase.Implementing
	h := newHarnessOf(t, restored)
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.conns.Register(testToken, h.conn)
	h.conn.SetStreaming(true)
	h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
	h.start(restored)

	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})

	if p := h.m.Claim().Pending; p != nil {
		t.Fatalf("the finished phase's task is still pending as %+v", p)
	}
	h.wantState(StateWorking)

	h.must(RequestDeliver{Claim: testToken, Task: "look at the tree"})
	h.wantPrompts(0)
	h.wantBudgets(Budgets{})

	h.must(StreamTurnEnd{Claim: testToken})

	if sent := h.wantPrompts(1)[0]; sent.Message != "look at the tree" {
		t.Errorf("prompt after the turn = %+v, want the operator's task", sent)
	}
}

func TestAFailedGetStateLeavesARestoredTurnRunning(t *testing.T) {
	t.Parallel()
	restored := fixture(StateWorking)
	h := newHarnessOf(t, restored)
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.conns.Register(testToken, h.conn)
	h.conn.FailGetState(context.DeadlineExceeded)
	h.start(restored)

	h.must(StreamHello{Claim: testToken, Generation: restored.Generation})
	h.wantState(StateWorking)
	if p := h.claim().Pending; p == nil || p.ID != restored.Pending.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the failed ask pending = %+v, want the turn's confirmed task kept", p)
	}
	h.observe(runtime.Alive)
	h.wantState(StateWorking)
	if warned := h.logs.lines("level=WARN", "unanswered"); len(warned) != 0 {
		t.Fatalf("warned after two unanswered asks: %q", warned)
	}
	h.observe(runtime.Alive)
	h.wantState(StateWorking)
	if warned := h.logs.lines("level=WARN", "unanswered", string(testToken)); len(warned) != 1 {
		t.Fatalf("after three unanswered asks warned %q, want one warning naming the claim", warned)
	}
	h.wantPrompts(0)

	h.conn.FailGetState(nil)
	h.conn.SetStreaming(false)
	h.observe(runtime.Alive)
	h.wantState(StateIdle)
	if p := h.claim().Pending; p == nil || p.ID != restored.Pending.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the answered ask pending = %+v, want the turn's task held for its own result", p)
	}
}

func TestASweepBeforeTheHelloLeavesTheRestartsQuestionForIt(t *testing.T) {
	t.Parallel()
	restored := fixture(StateWorking)
	h := newHarnessOf(t, restored)
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.start(restored)

	h.observe(runtime.Alive)
	h.wantState(StateWorking)

	h.conns.Register(testToken, h.conn)
	h.conn.SetStreaming(false)
	h.must(StreamHello{Claim: testToken, Generation: restored.Generation})
	h.wantState(StateIdle)
}

func TestAnOperatorsTaskSurvivesASuspensionAndGoesOnResume(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateRegistered)
	h.must(RequestDeliver{Claim: testToken, Task: "look at the tree"})
	h.wantPrompts(0)

	h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})
	h.wantState(StateSuspended)

	if pending := h.pending(); pending.Task != "look at the tree" {
		t.Fatalf("pending across the suspension = %+v, want the operator's task kept", pending)
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.Task != "look at the tree" {
		t.Fatalf("stored delivery across the suspension = %+v (%v), want the operator's task kept", stored, ok)
	}

	h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
	h.reach(StateReady)

	if sent := h.wantPrompts(1)[0]; sent.Message != "look at the tree" {
		t.Errorf("prompt after the resume = %+v, want the operator's task", sent)
	}
}

func TestAPersistentLateRefusalIsChargedAndNotResentOnTheSpot(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	refused := h.wantPrompts(1)[0].DeliveryID
	h.conn.SetStreaming(false)

	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: refused, Error: "No API key found for anthropic."})

	h.wantBudgets(Budgets{PromptFailures: 1})
	if prompts := h.conn.Prompts(); len(prompts) != 1 {
		t.Fatalf("prompts = %d, want the refused one alone: the retry waits for the sweep", len(prompts))
	}
	if kept := h.pending(); kept.ID != refused || !kept.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the refusal = %+v, want the task %s kept, unconfirmed, under its id", kept, refused)
	}

	h.advance(testRPC)
	h.observe(runtime.Alive)
	if sent := h.wantPrompts(2)[1]; sent.DeliveryID != refused {
		t.Fatalf("re-sent %+v at the sweep, want the task under its id %s", sent, refused)
	}
	h.wantBudgets(Budgets{PromptFailures: 1})
}

func TestAConfirmationDoesNotSurviveHalfWritten(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	sent := h.wantPrompts(base + 1)[base]

	h.store.fail("PutDelivery", errBoom)
	err := h.m.Handle(context.Background(), StreamTurnStart{Claim: testToken, DeliveryID: sent.DeliveryID})
	if err == nil {
		t.Fatal("the turn start reported success with the delivery write failing")
	}

	stored := h.store.load(testToken)
	if stored.State == StateWorking && (stored.Pending == nil || stored.Pending.ConfirmedAt.IsZero()) {
		t.Fatalf("the store holds a working claim whose delivery is unconfirmed: %+v, pending %+v",
			stored.State, stored.Pending)
	}
}

func TestARootArchitectsTaskIsHeldUntilItsRootHasAnArchitectToHearIt(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.token = rootToken
	hears := false
	asked := 0
	h.deps.RootHears = func(_ context.Context, c Claim, d Delivery) (bool, error) {
		asked++
		if c.Token != rootToken || d.Generation == 0 || d.Phase != "" {
			t.Errorf("RootHears asked about claim %s and delivery %+v, want only the root architect's task of a run", c.Token, d)
		}
		return hears, nil
	}
	c := rootClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: rootToken, Task: "a person decided on the tree", Generation: 2, Row: 7})
	h.wantPrompts(0)
	if p := h.pending(); p.Task != "a person decided on the tree" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending delivery = %+v, want the held task, unsent and unconfirmed", p)
	}
	h.wantBudgets(Budgets{})
	if asked == 0 {
		t.Fatal("the held task was never put to RootHears")
	}

	hears = true
	err := h.handle(RequestDeliver{Claim: rootToken, Task: "the next run's task", Generation: 3, Row: 11})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("the next run's deliver = %v, want it refused by the pending task", err)
	}
	sent := h.wantPrompts(1)[0]
	if sent.Message != "a person decided on the tree" {
		t.Fatalf("prompt = %q, want the task held through the park", sent.Message)
	}
}

func TestAnOperatorsTaskIsPromptedWhileTheRootHasNoArchitectToHearOne(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.token = rootToken
	h.deps.RootHears = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
	c := rootClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: rootToken, Task: "the operator's own task"})
	if sent := h.wantPrompts(1)[0]; sent.Message != "the operator's own task" {
		t.Fatalf("prompt = %q, want the operator's task sent", sent.Message)
	}
}
