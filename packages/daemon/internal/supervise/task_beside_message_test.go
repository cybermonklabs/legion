package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func waitEnded(h *harness) RequestDeliver {
	return RequestDeliver{Claim: h.token, Task: "Your declared wait has elapsed.", ID: "row-2", Phase: phase.Implementing,
		Generation: 1, WaitID: "wait-1"}
}

// An agent that ended its turn with no report still has its task. What the daemon has to tell it
// meanwhile must reach it, and must not cost it the task.
func TestAMessageForAnAgentThatStillOwesItsReportReachesItAndKeepsItsTask(t *testing.T) {
	t.Parallel()
	for name, message := range map[string]func(*harness) RequestDeliver{
		"the end of its declared wait": waitEnded,
		"news of a changed design": func(h *harness) RequestDeliver {
			return RequestDeliver{Claim: h.token, Task: "The approved design changed.", ID: "row-2", Phase: phase.Implementing,
				Generation: 1, NewsOnly: true}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, _ := phaseTaskTaken(t)
			h.must(StreamTurnEnd{Claim: h.token})
			wantCurrent(t, h, "before the message")
			if err := h.handle(message(h)); err != nil {
				t.Fatalf("the agent is idle, and its message was refused: %v", err)
			}
			if h.tasks.eventOf("row-2") == "" {
				t.Fatalf("the message was not published: %+v", h.tasks.all())
			}
			if got := h.currentTask(); got.Delivery.ID != "row-2" || !got.More || got.Started() {
				t.Fatalf("with a message unread and a task unreported the answer = %+v, want the message first, and that there is more", got)
			}
			h.must(StreamTurnStart{Claim: h.token})
			h.take()
			h.must(StreamTurnEnd{Claim: h.token})
			wantCurrent(t, h, "after the turn that read the message")
		})
	}
}

func TestANewProcessIsGivenBothTheUnreadMessageAndTheUnreportedTask(t *testing.T) {
	t.Parallel()
	h, _ := phaseTaskTaken(t)
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(waitEnded(h))
	h.restart()
	h.connect()
	if got := h.currentTask(); got.Delivery.ID != "row-2" || !got.More {
		t.Fatalf("after a restart the answer = %+v, want the message first, and that there is more", got)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.must(StreamTurnEnd{Claim: h.token})
	wantCurrent(t, h, "once the new process has read the message")
}

func TestAnUnreportedTaskIsInExactlyOnePlaceWhateverItsTurnsEndWrites(t *testing.T) {
	t.Parallel()
	h, _ := phaseTaskTaken(t)
	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(StreamTurnEnd{Claim: h.token}); err == nil {
		t.Fatal("control: the retirement's forced failure was not returned")
	}
	if stored := h.store.load(h.token); stored.Pending == nil || stored.Current != nil {
		t.Fatalf("a turn's end that the store refused left the slot %+v and the current task %+v, want the task in its slot alone", stored.Pending, stored.Current)
	}
	h.store.fail("RetireDelivery", nil)
	h.restart()
	wantCurrent(t, h, "after a daemon that died before the write")

	h, _ = phaseTaskTaken(t)
	h.must(StreamTurnEnd{Claim: h.token})
	if stored := h.store.load(h.token); stored.Pending != nil || stored.Current == nil || stored.Current.ID != "row-1" {
		t.Fatalf("a turn's end left the slot %+v and the current task %+v, want row-1 as the current task alone", stored.Pending, stored.Current)
	}
}

func TestATaskWhoseProcessDiesInItsTurnIsStillStarted(t *testing.T) {
	t.Parallel()
	h, _ := phaseTaskTaken(t)
	h.dies()
	h.wantState(StateLaunching)
	wantCurrent(t, h, "after its process died in the turn that took it")
}

func TestANewerTaskClearsTheUnreportedOne(t *testing.T) {
	t.Parallel()
	h, _ := phaseTaskTaken(t)
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(RequestDeliver{Claim: h.token, Task: "test the change", ID: "row-3", Phase: phase.Testing, Generation: 1,
		Entry: 2, PhaseAssignment: true, PhaseAssignmentEntry: 2})
	if got := h.currentTask(); got.Delivery.ID != "row-3" || got.More || h.store.load(h.token).Current != nil {
		t.Fatalf("after a newer task the answer = %+v and the store keeps %+v, want row-3 alone", got, h.store.load(h.token).Current)
	}
}
