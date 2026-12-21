package supervise

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// gatedStart holds StartAtBranch until the test lets it through, as the shim's start holds the
// send for as long as its jj commands run.
type gatedStart struct {
	*fake.Runtime
	entered chan struct{}
	release chan struct{}
}

func (g *gatedStart) StartAtBranch(ctx context.Context, loc runtime.Locator, at runtime.StartAt) (runtime.StartedAt, error) {
	g.entered <- struct{}{}
	<-g.release
	return g.Runtime.StartAtBranch(ctx, loc, at)
}

// A start of the working copy at the branch that runs out of the shim's budget is a refusal
// (runtime.ErrStartAtRefused): the task waits, charged nothing. A turn of the agent's own can
// start while that start runs, as the planner's turn of an Envoy order did 17 s before its
// start's 120 s timeout came back. With the send in flight that turn is taken for the task's
// (turnAnswers), so the refusal takes the confirmation back and leaves the claim working for the
// agent's turn: the start is not made under it, and a sweep meanwhile starts nothing. The task is
// not lost: the end of that turn makes the start again and sends the task behind what it moved.
func TestAStartRefusedUnderAnAgentsTurnIsMadeAgainWhenThatTurnEnds(t *testing.T) {
	t.Parallel()
	gate := &gatedStart{entered: make(chan struct{}, 1), release: make(chan struct{}, 2)}
	h := identityHarness(t, func(deps *Deps) {
		gate.Runtime = deps.Runtime.(*fake.Runtime)
		deps.Runtime = gate
		deps.StartAtRefused = func(context.Context, Claim, Delivery, string) error { return nil }
	})
	h.rt.FailStartAtBranch(startRefusal(`Command timed out after 120 s (ran 120.0 s): jj git fetch --remote origin --branch exact:"legion/LEGION-209" --branch exact:"main" -R /legion/workspaces/widgets/legion-209`))

	if err := h.m.Handle(h.ctx, nextChangeTask()); err != nil {
		t.Fatalf("queue the task: %v", err)
	}
	select {
	case <-gate.entered:
	case <-time.After(helperWait(t)):
		t.Fatal("the task's send made no start at the branch")
	}
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		t.Fatalf("the agent's own turn's start: %v", err)
	}
	gate.release <- struct{}{}
	h.settle(h.m)
	h.conn.SetStreaming(true) // the agent is in a turn the sweep now asks about

	h.wantState(StateWorking)
	h.wantCalls("StartAtBranch", 1)
	h.wantPrompts(0)
	if p := h.pending(); !p.ConfirmedAt.IsZero() || p.SendFailures != 1 {
		t.Fatalf("the delivery after the refused start = %+v, want it unconfirmed with one failed send", p)
	}
	h.observe(runtime.Alive)
	h.wantCalls("StartAtBranch", 1)

	h.conn.SetStreaming(false)
	h.rt.FailStartAtBranch(nil)
	h.rt.ScriptStartAtBranch(movedTo)
	gate.release <- struct{}{}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantCalls("StartAtBranch", 2)
	if sent := h.wantPrompts(1)[0]; sent.Message != startedNote(nextChangeAt, movedTo)+"implement the next change" {
		t.Fatalf("sent %q at the end of the agent's turn, want the task behind what the start moved", sent.Message)
	}
}
