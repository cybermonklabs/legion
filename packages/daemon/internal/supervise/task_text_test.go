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

// The task an implementer's step start queued, composed with the text of version 1 of its task's
// block, and the same task once version 2 changed that text alone.
const (
	textOneTask = "Continue the widget. Issue: LEGION-209. Phase: implementing. Task: a.\n```\nText one\n```\n"
	textTwoTask = "Continue the widget. Issue: LEGION-209. Phase: implementing. Task: a.\n```\nText two\n```\n"
)

// taskTextAnswer is a Deps.TaskText that answers task for every delivery, and records each
// delivery it was asked about, in order.
type taskTextAnswer struct {
	task  string
	asked []Delivery
}

func (a *taskTextAnswer) answer(_ context.Context, _ Claim, d Delivery) (string, []byte, error) {
	a.asked = append(a.asked, d)
	return a.task, d.News, nil
}

// taskTextHarness is a machine over the queued implementer claim whose Deps.TaskText is answer.
func taskTextHarness(t *testing.T, answer *taskTextAnswer) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.deps.TaskText = answer.answer
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

// stepStart is the implementer's step start of task a of run 7, queued from outbox row 41 with the
// text of version 1 of its task.
func stepStart() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: textOneTask, ID: "outbox:41", Row: 41, Phase: phase.Implementing, Generation: 7, Entry: 1,
		PlanTask: "a"}
}

// A later version of the plan can change only the text of a running task, and the claim of its
// step holds the start task it was queued with. The task is published as Deps.TaskText answers it
// at the send, under the same id, and written to the store before the publish goes, so a restart
// reads the task this send carried. TaskText is asked with the plan task the start named, which
// the store keeps with the delivery, so it reads the text of that task by its id.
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
		t.Fatalf("published %+v, want outbox:41 carrying the text TaskText answered, %q", sent, textTwoTask)
	}
	if stored, ok := h.store.delivery(testToken); !ok || stored.ID != "outbox:41" || stored.Task != textTwoTask || stored.PlanTask != "a" {
		t.Fatalf("stored delivery = %+v (held %t), want outbox:41 of plan task a holding the text it was sent with", stored, ok)
	}
}

// The step's agent is in the turn of its task when the version changes the text: nothing is
// published to it for the version. Its process then dies in that turn, and the task taken back is
// published to the relaunched agent, which can run in a fresh session, with the text TaskText
// answers then, behind the sentence of the interruption. The control is a TaskText that answers
// the text the task was queued with: the relaunched agent is then sent version 1's text.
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
			h.take()
			h.wantState(StateWorking)
			if p := h.pending(); p.ConfirmedAt.IsZero() {
				t.Fatalf("the working claim holds %+v, want its task confirmed by the agent's take", p)
			}
			asked := len(answer.asked)

			answer.task = tc.answers
			if len(answer.asked) != asked || len(h.prompts()) != 1 {
				t.Fatalf("the change of the text asked TaskText %d times and published %d tasks, want nothing in the turn", len(answer.asked)-asked, len(h.prompts())-1)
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

// The task the implementer's claim holds of plan task t-pr-b, its owner having stopped t-pr-b: the
// resume task a ready gave the worker of t-pr-b's step, of no entry, composed with t-pr-b's text.
// And the start of the step of t-mechanism, the task a later version gave in t-pr-b's place, at the
// entry the restart of the task raised on the implementer's phases row.
const (
	removedTask   = "Continue the widget. Issue: LEGION-209. Phase: implementing. Task: t-pr-b.\n```\nOpen pull request B.\n```\n"
	replacingTask = "Continue the widget. Issue: LEGION-209. Phase: implementing. Task: t-mechanism. " +
		"Reason: the owner gave version 2 of the plan while task t-pr-b was stopped.\n```\nBuild the mechanism.\n```\n"
)

// removedTaskResume is the delivery of removedTask from outbox row 41 of run 7, and
// replacingStart that of replacingTask from row 52 of the same run, at entry 2.
func removedTaskResume() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: removedTask, ID: "outbox:41", Row: 41, Phase: phase.Implementing, Generation: 7,
		PlanTask: "t-pr-b"}
}

func replacingStart() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: replacingTask, ID: "outbox:52", Row: 52, Phase: phase.Implementing, Generation: 7,
		Entry: 2, PlanTask: "t-mechanism"}
}

// The owner stops task t-pr-b while the implementer's claim holds a task of it that no turn has
// taken, and a later version replaces t-pr-b with t-mechanism, whose step's start reaches the
// claim as the daemon's outbox runs a start: the start recorded against the claim (StartedBy),
// which drops the stop's suspension held for the agent's ready, then its task. The start takes the
// held task's place, so the relaunch of the claim sends the agent t-mechanism's task, its Task line
// and its text, and nothing of t-pr-b's. The held task carries no entry, as the resume task a ready
// gives a worker does, so the step test the daemon answers (Deps.StepStands, here with the
// implementer's run at entry 2) keeps it. Each row is one way the claim comes to hold that task
// and one relaunch: the process died in the turn of the task, which took the task back, and the
// relaunch of that process comes up; and the task was queued while the claim's launch ran, the
// controller suspended the claim at its agent's ready, and the controller's resume brings it up.
//
// The fault it catches is a start of another plan task refused behind the held task: the relaunch
// then sends the removed task, and the replacing start waits until a turn has worked it.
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
			h.take()
			h.observe(runtime.Gone)
			if p := h.pending(); p.PlanTask != "t-pr-b" || !p.Interrupted || !p.ConfirmedAt.IsZero() {
				h.t.Fatalf("the relaunching claim holds %+v, want t-pr-b's task taken back from its turn", p)
			}
		}, func(h *harness) { h.relaunched() }},
		{"the controller's resume of the claim it suspended at its launch's ready", func(h *harness) {
			h.launch()
			h.must(removedTaskResume())
		}, func(h *harness) {
			if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the controller suspended it", By: SuspendedByController}); !errors.Is(err, ErrSuspendHeld) {
				h.t.Fatalf("the controller's suspension of the launching claim = %v, want it held for the agent's ready", err)
			}
			h.connect()
			h.register()
			h.ready()
			h.wantState(StateSuspended)
			h.must(RequestResume{Claim: testToken, By: SuspendedByController})
			h.relaunched()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
				return d.Phase == phase.Implementing && d.Generation == 7 && (d.Entry == 0 || d.Entry >= 2), nil
			}
			c := queuedClaim()
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			tc.hold(h)
			sent := len(h.prompts())
			if err := h.handle(RequestSuspend{Claim: testToken, Reason: "task t-pr-b of LEGION-209 was stopped by its owner", By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("the stop's suspension of the launching claim = %v, want it held for the agent's ready", err)
			}

			start := replacingStart()
			if err := h.m.StartedBy(h.ctx, start.Row, &start); err != nil {
				t.Fatalf("the replacing start's record against the claim: %v", err)
			}
			refused := h.handle(start)
			tc.bringUpOf(h)

			prompts := h.prompts()[sent:]
			if refused != nil || len(prompts) != 1 || prompts[0].DeliveryID != start.ID || !strings.HasSuffix(prompts[0].Message, replacingTask) ||
				strings.Contains(prompts[0].Message, "Task: t-pr-b.") || strings.Contains(prompts[0].Message, "Open pull request B.") {
				t.Fatalf("the replacing start's task was answered %v, and the relaunched agent was published %+v;\nwant that task queued in place of t-pr-b's, and the agent sent t-mechanism's start %s alone, ending with its task and naming nothing of t-pr-b's",
					refused, prompts, start.ID)
			}
			if p := h.pending(); p.ID != start.ID || p.PlanTask != "t-mechanism" {
				t.Fatalf("the claim holds %+v, want t-mechanism's start %s", p, start.ID)
			}
		})
	}
}

// Ready can arrive after StartedBy but before the outbox hands over the start's task. The
// replacing delivery, entry and handshake must already be stored before that ready can send.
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
		t.Fatalf("the fast ready published %+v, want only t-mechanism's start %s and none of t-pr-b's work", prompts, start.ID)
	}
	if pending := h.pending(); pending.ID != start.ID || pending.PlanTask != start.PlanTask {
		t.Fatalf("pending = %+v, want the replacing start kept after its later handover", pending)
	}
}

// Only a higher entry's phase start of another named plan task in the same run replaces the
// held task. In particular, changing a task's text alone gives it no replacement start.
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

// A published task's publication stands on its holder's subject until its take or its bound
// decides it: the agent may take its card at any step. Replacing its delivery would leave the
// agent working a task the claim no longer holds, and the replacing start unsent.
func TestAReplacingPlanTaskStartWaitsForAStandingPublication(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	held := removedTaskResume()
	h.must(held)
	if p := h.pending(); p.EventID == "" || p.EventID != h.tasks.eventOf(held.ID) {
		t.Fatalf("the held task %+v keeps no event id of its publication, want the one its publish stored", p)
	}
	start := replacingStart()
	if err := h.m.StartedBy(h.ctx, start.Row, &start); err != nil {
		t.Fatalf("record the replacing start: %v", err)
	}
	if p := h.pending(); p.ID != held.ID {
		t.Fatalf("after StartedBy pending = %+v, want the published task's delivery kept", p)
	}
	err := h.handle(start)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("the replacing start answered %v, want it to wait for the standing publication", err)
	}
	if p := h.pending(); p.ID != held.ID || p.PlanTask != held.PlanTask {
		t.Fatalf("pending = %+v, want the published task kept", p)
	}
	h.wantPrompts(1)
}

// A delivery that names no phase or no run is no phase worker's start, and none is put to
// TaskText: an operator's own delivery and a delivery of no phase.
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
			t.Fatalf("published %+v, want the task as it was queued", sent)
		}
	}
}

// The daemon's own delivery of a relaunch's record, which the machine queues once the process of
// an idle claim is gone and launched again (queueRelaunch), names no phase and no run, so the phase
// test of currentTaskText leaves it out and it is never put to TaskText: it is sent as its
// sentence alone. The fault is a relaunch delivery that carried a phase, which a test of its id
// alone would have had to keep out.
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
		t.Fatalf("the claim was published %+v and TaskText was asked about %+v, want the relaunch's delivery published last and no ask", prompts, answer.asked)
	}
}

// A held task that carries news of the approved design is rendered from its news (currentNews), so
// a later text of its task's block reaches the published message through that news: Deps.TaskText
// answers the news rewritten, and the render's task and news are written together, under the same
// id. A render that fails writes nothing, so the stored task keeps the news its text names.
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
			if err := h.store.PutClaim(h.ctx, c); err != nil {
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
				t.Fatalf("published %+v, want outbox:41 carrying %q", sent, want)
			}
		})
	}
}
