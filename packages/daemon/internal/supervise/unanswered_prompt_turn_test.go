package supervise

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A send whose prompt frame was written and whose answer did not come within its wait reaches a
// slow agent all the same, which takes the prompt after the wait and runs its turn. The sweep's
// re-send then finds the agent in a turn the daemon has not seen start, and that turn's own start
// names no prompt. Through that turn the claim is read on the entry ServingAt answers, which is
// the entry the completion route weighs every completion of the turn against
// (intake.EntryFence): read on the entry before the task's, the worker's completion of the task
// is refused HANDOFF_STALE_ENTRY and the worker is told to wait for a task the daemon then retires
// at the turn's result, which is the stall a step-models chain run met under load.
//
// The control is a send that failed before its prompt was written: no prompt of the task can be
// running, so the turn is the agent's own and the claim stays on the entry it served.
func TestATurnTheDaemonInfersAfterAPromptWrittenWithNoAnswerIsThatTasksTurn(t *testing.T) {
	t.Parallel()
	unanswered := fmt.Errorf("%w: worker-stream: legion-implementer prompt: %w", runtime.ErrPromptUnanswered, context.DeadlineExceeded)
	for _, tc := range []struct {
		name  string
		fail  error
		entry int64
	}{
		{name: "the prompt was written and no answer came", fail: unanswered, entry: 2},
		{name: "the send failed before its prompt was written", fail: errBoom, entry: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := adoptingHarness(t)

			// Entry 1's task: sent, taken, run and retired, so the claim serves entry 1.
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
			h.must(StreamTurnStart{Claim: testToken, DeliveryID: h.pending().ID})
			h.must(StreamTurnEnd{Claim: testToken})
			if got := h.claim().ServingEntry(""); got != 1 {
				t.Fatalf("after entry 1's turn the claim serves entry %d, want 1", got)
			}

			// Entry 2's send fails.
			h.conn.FailPrompt(tc.fail)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
			h.conn.FailPrompt(nil)
			task := h.pending()
			if task.Entry != 2 || !task.ConfirmedAt.IsZero() {
				t.Fatalf("after the failed send the claim holds %+v, want entry 2's task unconfirmed", task)
			}

			// The sweep's re-send finds the agent in a turn the daemon has not seen start, and that
			// turn's own start arrives, naming no prompt.
			h.conn.SetStreaming(true)
			h.observe(runtime.Alive)
			if lines := h.logs.lines(`msg="supervise: the agent is in a turn the daemon has not seen start`); len(lines) != 1 {
				t.Fatalf("logged %v, want the re-send held for one turn the daemon has not seen start", lines)
			}
			h.mustQuiet(StreamTurnStart{Claim: testToken})

			if _, entry := h.claim().ServingAt(7, phase.Implementing, ""); entry != tc.entry {
				t.Fatalf("in that turn the claim serves entry %d, want %d: it is the entry a completion of the turn is weighed against",
					entry, tc.entry)
			}
			if tc.entry != 2 {
				return
			}

			// The turn ends and its result comes, as the chain's did: the task is served, and no
			// prompt of it is sent again.
			h.conn.SetStreaming(false)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			h.mustQuiet(StreamPromptResult{Claim: testToken, DeliveryID: task.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
			if c := h.claim(); c.Pending != nil || c.ServingEntry("") != 2 {
				t.Fatalf("after the turn's result the claim holds %+v and serves entry %d, want the task retired at entry 2",
					c.Pending, c.ServingEntry(""))
			}
			h.wantPrompts(2)
		})
	}
}
