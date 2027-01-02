package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	textOneTask = "Continue the widget. Issue: LEGION-209. Phase: implementing. Task: a.\n```\nText one\n```\n"
	textTwoTask = "Continue the widget. Issue: LEGION-209. Phase: implementing. Task: a.\n```\nText two\n```\n"
)

type taskTextAnswer struct {
	task string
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

func TestAHeldStepTaskIsSentWithTheTextOfItsTaskAtTheSend(t *testing.T) {
	t.Parallel()
	answer := &taskTextAnswer{task: textTwoTask}
	h := taskTextHarness(t, answer)
	h.reach(StateReady)

	h.must(stepStart())

	if len(answer.asked) != 1 || answer.asked[0].Task != textOneTask || answer.asked[0].PlanTask != "a" {
		t.Fatalf("TaskText was asked about %+v, want once, about the task as the start queued it, of plan task a", answer.asked)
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
			asked := len(answer.asked)

			answer.task = tc.answers
			if len(answer.asked) != asked {
				t.Fatalf("the change of the text asked TaskText %d times and sent prompts, want nothing in the turn", len(answer.asked)-asked)
			}
			h.observe(runtime.Gone)
			h.relaunched()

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
		}, func(h *harness) { h.relaunched() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			c := queuedClaim()
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			tc.hold(h)
			h.must(RequestEnd{Claim: testToken, Reason: "task t-pr-b of LEGION-209 was stopped by its owner"})
			h.wantState(StateQueued)

			start := replacingStart()
			if err := h.m.StartedBy(h.ctx, start.Row, &start); err != nil {
				t.Fatalf("the replacing start's record against the claim: %v", err)
			}
			refused := h.handle(start)
			h.must(RequestSpawn{Claim: testToken})
			tc.bringUpOf(h)

			if refused != nil {
				t.Fatalf("the replacing start's task was answered %v, and the relaunched agent was sent;\nwant that task queued in place of t-pr-b's, and the agent sent t-mechanism's start %s alone, ending with its task and naming nothing of t-pr-b's",
					refused, start.ID)
			}
		})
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
	if stored := h.store.load(testToken); stored.GivenEntry != start.Entry || stored.Handshake.Entry != start.Entry || stored.Handshake.Generation != start.Generation {
		t.Fatalf("before ready the store holds %+v, want the replacing delivery, entry and handshake", stored)
	}

	h.relaunched()
	h.must(start)

}

func TestAReplacingPlanTaskStartWaitsForAnOutstandingPrompt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	held := removedTaskResume()
	h.must(held)
	start := replacingStart()
	if err := h.m.StartedBy(h.ctx, start.Row, &start); err != nil {
		t.Fatalf("record the replacing start: %v", err)
	}
	_ = h.handle(start)
}

func TestTheDeliveryOfARelaunchsRecordIsNeverPutToTaskText(t *testing.T) {
	t.Parallel()
	answer := &taskTextAnswer{task: textTwoTask}
	h := taskTextHarness(t, answer)
	h.reach(StateIdle)
	h.observe(runtime.Gone)
	h.relaunched()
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
			c := queuedClaim()
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)

			err := h.handle(newsStart("outbox:41", 41))
			if tc.fails {
				return
			}
			if err != nil {
				t.Fatalf("the send answered %v and stored (held), want outbox:41 holding the render of the later news and that news", err)
			}
		})
	}
}
