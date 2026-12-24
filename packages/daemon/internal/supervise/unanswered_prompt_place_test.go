package supervise

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	noPromptLine   = "supervise: the agent is in no prompt, so the task's prompt that got no answer will start no turn"
	keptUnsentLine = "supervise: the task no longer holds, but its prompt got no answer and the agent may still run it"
)

var errNoGetState = errors.New("the shim did not answer get_state in time")

func parkedTask(t *testing.T, h *harness, first RequestDeliver) Delivery {
	t.Helper()
	h.conn.SetStreaming(true)
	h.conn.FailPrompt(unansweredFrame)
	h.must(first)
	task := h.pending()
	if task.ID != first.ID || !task.ConfirmedAt.IsZero() {
		t.Fatalf("after the send with no answer the claim holds %+v, want %s unconfirmed", task, first.ID)
	}
	return task
}

func TestATaskWhosePromptGotNoAnswerKeepsItsPlace(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	look1, look2 := CheckLook{Look: 1, OpenedAt: opened}, CheckLook{Look: 2, OpenedAt: opened}
	const look1ID, look2ID = "LOOKID00000000000000000001", "LOOKID00000000000000000002"
	lookTask := RequestDeliver{Claim: testToken, ID: "outbox:1", Row: 1, Task: "Production check of LEGION-209 (look 1).",
		Generation: 1, CheckLook: look1, LookID: look1ID}
	stepTask := RequestDeliver{Claim: testToken, ID: "outbox:1", Row: 1, Task: "Build task a.", Phase: phase.Implementing,
		Generation: 7, Entry: 1, PlanTask: "a"}
	for _, tc := range []struct {
		name  string
		first RequestDeliver
		act   func(*harness, *lookFence) error
		want  error
	}{
		{name: "a start of another plan task of its run", first: stepTask, want: ErrDeliveryPending,
			act: func(h *harness, _ *lookFence) error {
				return h.handle(RequestDeliver{Claim: testToken, ID: "outbox:2", Row: 2, Task: "Build task b.", Phase: phase.Implementing,
					Generation: 7, Entry: 2, PlanTask: "b"})
			}},
		{name: "the next look's task after its look ended", first: lookTask, want: ErrDeliveryPending,
			act: func(h *harness, fence *lookFence) error {
				fence.open(look2, look2ID)
				return h.handle(RequestDeliver{Claim: testToken, ID: "outbox:2", Row: 2, Task: "Production check of LEGION-209 (look 2).",
					Generation: 1, CheckLook: look2, LookID: look2ID})
			}},
		{name: "the workflow's retirement of its stopped phase", first: stepTask, want: ErrTaskSending,
			act: func(h *harness, _ *lookFence) error {
				_, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, 7, 0)
				return err
			}},
		{name: "the retirement of its ended look's task", first: lookTask, want: ErrTaskSending,
			act: func(h *harness, fence *lookFence) error {
				fence.open(look2, look2ID)
				_, err := h.m.RetireLookTask(h.ctx, look1, false)
				return err
			}},
		{name: "a sweep after its look ended", first: lookTask,
			act: func(h *harness, fence *lookFence) error {
				fence.open(look2, look2ID)
				sent := len(h.prompts())
				h.observe(runtime.Alive)
				if lines := h.logs.lines(keptUnsentLine, lookTask.ID); len(lines) != 1 {
					h.t.Fatalf("lines of the task kept unsent = %v, want one", lines)
				}
				if prompts := h.prompts(); len(prompts) != sent {
					h.t.Fatalf("prompts after the sweep = %+v, want none more: the ended look's task is not sent", prompts[sent:])
				}
				return nil
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, fence := newLookHarness(t, queuedClaim())
			fence.open(look1, look1ID)
			h.reach(StateReady)
			task := parkedTask(t, h, tc.first)

			err := tc.act(h, fence)
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("the act over the task whose prompt got no answer = %v, want %v", err, tc.want)
			}
			if p := h.pending(); p.ID != task.ID {
				t.Fatalf("the claim holds %+v, want %s kept in its place while its prompt may still run", p, task.ID)
			}
		})
	}
}

func TestATaskATurnTookWhileItsSendHadNoAnswerKeepsItsPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		sendOut bool
	}{
		{name: "while the send is out", sendOut: true},
		{name: "after the send got no answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, gate, handle := sendGatedReady(t)

			handle(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			handle(StreamTurnStart{Claim: testToken, DeliveryID: h.pending().ID})
			handle(StreamTurnEnd{Claim: testToken})
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

			h.conn.FailPrompt(unansweredFrame)
			gate.hold()
			handle(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
			gate.waitHeld(t, "entry 2's send")
			task := h.pending()
			handle(StreamTurnStart{Claim: testToken})
			if !tc.sendOut {
				gate.release <- struct{}{}
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			}
			if p := h.pending(); p.ID != task.ID || p.ConfirmedAt.IsZero() {
				t.Fatalf("the claim holds %+v, want %s confirmed by the turn", p, task.ID)
			}

			err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "implement the plan a third time", Phase: phase.Implementing, Generation: 7, Entry: 3})
			if tc.sendOut {
				gate.release <- struct{}{}
			}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("the newer task = %v, want it refused behind the task whose prompt has no answer", err)
			}
			if p := h.pending(); p.ID != task.ID {
				t.Fatalf("the claim holds %+v, want %s kept in its place", p, task.ID)
			}
		})
	}
}

func TestASendWithNoAnswerCountsNoFailedSend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		fail     error
		failures int
	}{
		{name: "the prompt was written and no answer came", fail: unansweredFrame, failures: 0},
		{name: "the send failed before its prompt was written", fail: errBoom, failures: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := readyHarness(t)
			h.conn.FailPrompt(tc.fail)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})

			p := h.pending()
			if p.SendFailures != tc.failures || (tc.failures == 0) != (p.LastSendError == "") {
				t.Fatalf("after the send the claim holds %+v, want %d failed sends", p, tc.failures)
			}
			if stored, ok := h.store.delivery(testToken); !ok || stored.SendFailures != tc.failures {
				t.Fatalf("the store holds %+v (held %t), want %d failed sends", stored, ok, tc.failures)
			}
		})
	}
}

func TestTheAgentInNoPromptEndsWhatAPromptWithNoAnswerStoodFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		asked    func(*harness)
		resend   error
		ended    bool
		failures int
		entry    int64
	}{
		{name: "the agent says it is in no prompt", asked: func(*harness) {}, resend: errBoom, ended: true, failures: 2, entry: 1},
		{name: "the agent says it is in a prompt", asked: func(h *harness) { h.conn.SetStreaming(true) }, resend: unansweredFrame, entry: 2},
		{name: "the agent does not say", asked: func(h *harness) { h.conn.FailGetState(errNoGetState) }, resend: unansweredFrame, entry: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := readyHarness(t)
			servingEntryOne(t, h)
			h.conn.FailPrompt(unansweredFrame)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
			task := h.pending()

			tc.asked(h)
			h.conn.FailPrompt(tc.resend)
			h.observe(runtime.Alive)
			h.conn.FailPrompt(nil)
			h.conn.FailGetState(nil)
			h.conn.SetStreaming(false)

			if lines := h.logs.lines(noPromptLine, task.ID); (len(lines) == 1) != tc.ended || len(lines) > 1 {
				t.Fatalf("lines of the agent in no prompt = %v, want one: %t", lines, tc.ended)
			}
			if prompts := h.prompts(); len(prompts) < 3 || prompts[len(prompts)-1].DeliveryID != task.ID {
				t.Fatalf("prompts = %+v, want the sweep's send of %s under its id", prompts, task.ID)
			}
			if p := h.pending(); p.SendFailures != tc.failures {
				t.Fatalf("after the sweep the claim holds %+v, want %d failed sends", p, tc.failures)
			}
			h.mustQuiet(StreamTurnStart{Claim: testToken})
			if _, entry := h.claim().ServingAt(7, phase.Implementing, ""); entry != tc.entry {
				t.Fatalf("in the turn after the sweep the claim serves entry %d, want %d", entry, tc.entry)
			}
		})
	}
}
