package supervise

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	textOneTask = "Continue the widget. Issue: LEGION-209. Phase: implementing. Task: a.\n```\nText one\n```\n"
	textTwoTask = "Continue the widget. Issue: LEGION-209. Phase: implementing. Task: a.\n```\nText two\n```\n"
)

type taskTextAnswer struct {
	task  string
	asked []Delivery
}

func (a *taskTextAnswer) answer(_ context.Context, _ Claim, d Delivery) (string, []byte, error) {
	a.asked = append(a.asked, d)
	return a.task, d.News, nil
}

func taskTextHarness(t *testing.T, answer *taskTextAnswer) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.deps.TaskText = answer.answer
	c := queuedClaim()
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func stepStart() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: textOneTask, ID: "outbox:41", Row: 41, Phase: phase.Implementing, Generation: 7, Entry: 1,
		PlanTask: "a"}
}

func TestAHeldStepTaskIsSentWithTheTextOfItsTaskAtTheSend(t *testing.T) {
	t.Parallel()
	answer := &taskTextAnswer{task: textTwoTask}
	h := taskTextHarness(t, answer)
	h.reach(StateReady)

	h.must(stepStart())

	if len(answer.asked) != 1 || answer.asked[0].Task != textOneTask || answer.asked[0].PlanTask != "a" {
		t.Fatalf("TaskText was asked about %+v, want once, about the task as the start queued it, of plan task a", answer.asked)
	}
	if sent := h.wantPrompts(1)[0]; sent.DeliveryID != "outbox:41" || sent.Message != textTwoTask {
		t.Fatalf("prompt = %+v, want outbox:41 carrying the text TaskText answered, %q", sent, textTwoTask)
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.ID != "outbox:41" || stored.Task != textTwoTask || stored.PlanTask != "a" {
		t.Fatalf("stored delivery = %+v (held %t), want outbox:41 of plan task a holding the text it was sent with", stored, ok)
	}
}

func TestATaskTakenBackFromATurnIsSentAgainWithTheTextOfItsTaskThen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, answers, want, not string
	}{
		{"a later text", textTwoTask, "Text two", "Text one"},
		{"control: the text it was queued with", textOneTask, "Text one", "Text two"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := &taskTextAnswer{task: textOneTask}
			h := taskTextHarness(t, answer)
			h.reach(StateReady)
			h.must(stepStart())
			h.must(StreamTurnStart{Claim: testToken})
			h.wantState(StateWorking)
			if p := h.pending(); p.ConfirmedAt.IsZero() {
				t.Fatalf("the working claim holds %+v, want its task confirmed by the turn", p)
			}
			asked := len(answer.asked)

			answer.task = tc.answers
			if len(answer.asked) != asked || len(h.prompts()) != 1 {
				t.Fatalf("the change of the text asked TaskText %d times and sent %d prompts, want nothing in the turn", len(answer.asked)-asked, len(h.prompts())-1)
			}
			h.observe(runtime.Gone)
			h.relaunched()

			sent, p := h.wantPrompts(2)[1], h.pending()
			if !p.Interrupted || sent.DeliveryID != p.ID || !strings.HasSuffix(sent.Message, tc.answers) ||
				!strings.Contains(sent.Message, tc.want) || strings.Contains(sent.Message, tc.not) {
				t.Fatalf("the relaunched agent was sent %+v as %+v, want the task taken back, interrupted, ending with %q", sent, p, tc.answers)
			}
			if last := answer.asked[len(answer.asked)-1]; last.Task != textOneTask || !last.Interrupted {
				t.Fatalf("TaskText was last asked about %+v, want the task taken back as the start queued it", last)
			}
		})
	}
}

const (
	removedTask   = "Continue the widget. Issue: LEGION-209. Phase: implementing. Task: t-pr-b.\n```\nOpen pull request B.\n```\n"
	replacingTask = "Continue the widget. Issue: LEGION-209. Phase: implementing. Task: t-mechanism. " +
		"Reason: the owner gave version 2 of the plan while task t-pr-b was stopped.\n```\nBuild the mechanism.\n```\n"
)

func removedTaskResume() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: removedTask, ID: "outbox:41", Row: 41, Phase: phase.Implementing, Generation: 7,
		PlanTask: "t-pr-b"}
}

func replacingStart() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: replacingTask, ID: "outbox:52", Row: 52, Phase: phase.Implementing, Generation: 7,
		Entry: 2, PlanTask: "t-mechanism"}
}

func TestARelaunchSendsTheStartOfTheTaskThatReplacedAStoppedTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		hold      func(h *harness)
		bringUpOf func(h *harness)
	}{
		{"the relaunch of the process that died in the task's turn", func(h *harness) {
			h.reach(StateReady)
			h.must(removedTaskResume())
			h.must(StreamTurnStart{Claim: testToken})
			h.observe(runtime.Gone)
			if p := h.pending(); p.PlanTask != "t-pr-b" || !p.Interrupted || !p.ConfirmedAt.IsZero() {
				h.t.Fatalf("the relaunching claim holds %+v, want t-pr-b's task taken back from its turn", p)
			}
		}, func(h *harness) { h.relaunched() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
				return d.Phase == phase.Implementing && d.Generation == 7 && (d.Entry == 0 || d.Entry >= 2), nil
			}
			c := queuedClaim()
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			tc.hold(h)
			sent := len(h.prompts())
			h.must(RequestEnd{Claim: testToken, Reason: "task t-pr-b of LEGION-209 was stopped by its owner"})
			h.wantState(StateQueued)

			start := replacingStart()
			if err := h.m.StartedBy(h.ctx, start.Row, &start); err != nil {
				t.Fatalf("the replacing start's record against the claim: %v", err)
			}
			refused := h.handle(start)
			h.must(RequestSpawn{Claim: testToken})
			tc.bringUpOf(h)

			prompts := h.prompts()[sent:]
			if refused != nil || len(prompts) != 1 || prompts[0].DeliveryID != start.ID || !strings.HasSuffix(prompts[0].Message, replacingTask) ||
				strings.Contains(prompts[0].Message, "Task: t-pr-b.") || strings.Contains(prompts[0].Message, "Open pull request B.") {
				t.Fatalf("the replacing start's task was answered %v, and the relaunched agent was sent %+v;\nwant that task queued in place of t-pr-b's, and the agent sent t-mechanism's start %s alone, ending with its task and naming nothing of t-pr-b's",
					refused, prompts, start.ID)
			}
			if p := h.pending(); p.ID != start.ID || p.PlanTask != "t-mechanism" {
				t.Fatalf("the claim holds %+v, want t-mechanism's start %s", p, start.ID)
			}
		})
	}
}

// TestAnEndFromBeforeTheLastStartLeavesTheWorker gives a machine an end and a close of its issue, each with a number from
// before or after the worker's last start. A start row also gives the worker its task before it asks for the launch. The
// number of a start for a task counts as soon as the start has it, and after a restart of the daemon.
func TestAnEndFromBeforeTheLastStartLeavesTheWorker(t *testing.T) {
	t.Parallel()
	const started = 20
	for _, start := range []struct {
		name  string
		start func(*harness) int64
	}{
		{"a start row that gave its task", func(h *harness) int64 {
			start := replacingStart()
			if err := h.m.StartedBy(h.ctx, start.Row, &start); err != nil {
				h.t.Fatalf("record the start row: %v", err)
			}
			if p := h.m.Claim().Pending; p == nil || p.ID != start.ID {
				h.t.Fatalf("the start row left the worker the task %+v, want its own %s", p, start.ID)
			}
			return start.Row
		}},
		{"a start for a task that is not stored yet", func(h *harness) int64 {
			h.m.OrderTaskStart(started)
			return started
		}},
		{"a start for a task, before a restart of the daemon", func(h *harness) int64 {
			h.m.OrderTaskStart(started)
			if err := h.m.KeepTaskStart(h.ctx); err != nil {
				h.t.Fatalf("store the number of the start: %v", err)
			}
			h.restart()
			return started
		}},
	} {
		for _, end := range []struct {
			name string
			end  func(row int64) Event
		}{
			{"an end", func(row int64) Event {
				return RequestEnd{Claim: testToken, Reason: "the end of the test", StartRow: row}
			}},
			{"a close of the issue", func(row int64) Event { return RequestIssueClose{Claim: testToken, Row: row} }},
		} {
			for _, order := range []struct {
				name  string
				after int64
				stays bool
			}{{"from before the start", -1, true}, {"from after the start", 1, false}} {
				t.Run(start.name+"/"+end.name+" "+order.name, func(t *testing.T) {
					t.Parallel()
					h := newHarness(t)
					h.launch()
					h.must(removedTaskResume())
					row := start.start(h)
					before := h.m.Claim()

					if err := h.handle(end.end(row + order.after)); err != nil && !errors.Is(err, ErrIssueCloseSuperseded) {
						t.Fatalf("the end was answered %v", err)
					}

					c := h.m.Claim()
					if stays := c.State == before.State && c.Pending != nil && c.Pending.ID == before.Pending.ID; stays != order.stays || stays == c.RunsNothing() {
						t.Fatalf("after the end the worker went from %s to %s with the task %+v, want it left alone: %t", before.State, c.State, c.Pending, order.stays)
					}
				})
			}
		}
	}
}

func TestAReplacingPlanTaskStartIsDurableBeforeAFastReady(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.must(removedTaskResume())
	start := replacingStart()

	if err := h.m.StartedBy(h.ctx, start.Row, &start); err != nil {
		t.Fatalf("record the replacing start: %v", err)
	}
	if stored := h.store.load(testToken); stored.Pending == nil || stored.Pending.ID != start.ID ||
		stored.Pending.PlanTask != start.PlanTask || stored.GivenEntry != start.Entry ||
		stored.Handshake.Entry != start.Entry || stored.Handshake.Generation != start.Generation {
		t.Fatalf("before ready the store holds %+v, want the replacing delivery, entry and handshake", stored)
	}

	h.relaunched()
	h.must(start)

	prompts := h.wantPrompts(1)
	if prompts[0].DeliveryID != start.ID || !strings.HasSuffix(prompts[0].Message, replacingTask) ||
		strings.Contains(prompts[0].Message, "Task: t-pr-b.") || strings.Contains(prompts[0].Message, "Open pull request B.") {
		t.Fatalf("the fast ready sent %+v, want only t-mechanism's start %s and none of t-pr-b's work", prompts, start.ID)
	}
	if pending := h.pending(); pending.ID != start.ID || pending.PlanTask != start.PlanTask {
		t.Fatalf("pending = %+v, want the replacing start kept after its later handover", pending)
	}
}

func TestAPlanTaskStartSupersedesOnlyAnotherTasksEarlierStartInItsRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*Delivery, *RequestDeliver)
		want   bool
	}{
		{"another task replaces a resume", func(*Delivery, *RequestDeliver) {}, true},
		{"another task replaces an earlier entry", func(d *Delivery, _ *RequestDeliver) { d.Entry = 1 }, true},
		{"the same task", func(d *Delivery, r *RequestDeliver) { r.PlanTask = d.PlanTask }, false},
		{"another run", func(_ *Delivery, r *RequestDeliver) { r.Generation++ }, false},
		{"no run", func(d *Delivery, r *RequestDeliver) { d.Generation, r.Generation = 0, 0 }, false},
		{"no new entry", func(_ *Delivery, r *RequestDeliver) { r.Entry = 0 }, false},
		{"the same entry", func(d *Delivery, r *RequestDeliver) { d.Entry = r.Entry }, false},
		{"an earlier entry", func(d *Delivery, r *RequestDeliver) { d.Entry = r.Entry + 1 }, false},
		{"an unnamed held task", func(d *Delivery, _ *RequestDeliver) { d.PlanTask = "" }, false},
		{"an unnamed start", func(_ *Delivery, r *RequestDeliver) { r.PlanTask = "" }, false},
		{"a held task of no phase", func(d *Delivery, _ *RequestDeliver) { d.Phase = "" }, false},
		{"a start of no phase", func(_ *Delivery, r *RequestDeliver) { r.Phase = "" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Delivery{PlanTask: "t-pr-b", Phase: phase.Implementing, Generation: 7}
			request := replacingStart()
			tc.change(&d, &request)
			if got := d.SupersededByPlanTask(request); got != tc.want {
				t.Fatalf("the held task %+v is superseded by %+v: %t, want %t", d, request, got, tc.want)
			}
		})
	}
}

func TestAReplacingPlanTaskStartWaitsForAnOutstandingPrompt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	held := removedTaskResume()
	h.must(held)
	if len(h.outstanding()) != 1 {
		t.Fatal("the held task has no outstanding prompt")
	}
	start := replacingStart()
	if err := h.m.StartedBy(h.ctx, start.Row, &start); err != nil {
		t.Fatalf("record the replacing start: %v", err)
	}
	if p := h.pending(); p.ID != held.ID || len(h.outstanding()) != 1 {
		t.Fatalf("after StartedBy pending = %+v with %v outstanding, want the original prompt's delivery kept", p, h.outstanding())
	}
	err := h.handle(start)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("the replacing start answered %v, want it to wait for the outstanding prompt", err)
	}
	if p := h.pending(); p.ID != held.ID || p.PlanTask != held.PlanTask {
		t.Fatalf("pending = %+v, want the outstanding prompt's task kept", p)
	}
	h.wantPrompts(1)
}

func TestADeliveryOfNoPhaseOrNoRunIsNeverPutToTaskText(t *testing.T) {
	t.Parallel()
	for _, request := range []RequestDeliver{
		{Claim: testToken, Task: textOneTask, ID: "operator:1", Generation: 7},
		{Claim: testToken, Task: textOneTask, ID: "outbox:42", Row: 42, Phase: phase.Implementing},
	} {
		answer := &taskTextAnswer{task: textTwoTask}
		h := taskTextHarness(t, answer)
		h.reach(StateReady)
		h.must(request)
		if len(answer.asked) != 0 {
			t.Fatalf("TaskText was asked about %+v, want never", answer.asked)
		}
		if sent := h.wantPrompts(1)[0]; sent.Message != textOneTask {
			t.Fatalf("prompt = %+v, want the task as it was queued", sent)
		}
	}
}

func TestTheDeliveryOfARelaunchsRecordIsNeverPutToTaskText(t *testing.T) {
	t.Parallel()
	answer := &taskTextAnswer{task: textTwoTask}
	h := taskTextHarness(t, answer)
	h.reach(StateIdle)
	h.observe(runtime.Gone)
	h.relaunched()
	p := h.pending()
	if !p.Relaunch() || p.Phase != "" || p.Generation != 0 {
		t.Fatalf("the relaunched idle claim holds %+v, want the daemon's own delivery of the relaunch's record, with no phase and no run", p)
	}
	if prompts := h.prompts(); len(prompts) == 0 || prompts[len(prompts)-1].DeliveryID != p.ID || len(answer.asked) != 0 {
		t.Fatalf("the claim was sent %+v and TaskText was asked about %+v, want the relaunch's delivery sent last and no ask", prompts, answer.asked)
	}
}

func TestAHeldTaskWithNewsTakesALaterTextOnlyWithItsRender(t *testing.T) {
	t.Parallel()
	const later = `{"task":"the start's own text with a later task text"}`
	for _, tc := range []struct {
		name  string
		fails bool
	}{{"the render answers", false}, {"the render fails", true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.TaskText = func(_ context.Context, _ Claim, d Delivery) (string, []byte, error) {
				return d.Task, []byte(later), nil
			}
			h.deps.DesignNews = func(_ context.Context, _ Claim, d Delivery) (string, []byte, error) {
				if tc.fails {
					return "", nil, errBoom
				}
				return "rendered from " + string(d.News), d.News, nil
			}
			c := queuedClaim()
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)

			err := h.handle(newsStart("outbox:41", 41))
			stored, ok := h.store.delivery(testToken)
			if tc.fails {
				if !ok || stored.Task != queuedTask || !bytes.Equal(stored.News, []byte(queuedNews)) {
					t.Fatalf("a failed render (the send answered %v) left the stored delivery %+v (held %t), want the task as the start queued it, with the news its text names",
						err, stored, ok)
				}
				return
			}
			want := "rendered from " + later
			if err != nil || !ok || stored.ID != "outbox:41" || stored.Task != want || !bytes.Equal(stored.News, []byte(later)) {
				t.Fatalf("the send answered %v and stored %+v (held %t), want outbox:41 holding the render of the later news and that news", err, stored, ok)
			}
			if sent := h.wantPrompts(1)[0]; sent.DeliveryID != "outbox:41" || sent.Message != want {
				t.Fatalf("prompt = %+v, want outbox:41 carrying %q", sent, want)
			}
		})
	}
}
