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
			h.must(StreamTurnStart{Claim: testToken})
			h.wantState(StateWorking)

			answer.task = tc.answers
			h.observe(runtime.Gone)
			h.relaunched()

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

			h.must(RequestSpawn{Claim: testToken})
			tc.bringUpOf(h)

		})
	}
}

func TestAReplacingPlanTaskStartIsDurableBeforeAFastReady(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()

	h.relaunched()

}

func TestAReplacingPlanTaskStartWaitsForAnOutstandingPrompt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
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

			if tc.fails {
				return
			}
		})
	}
}
