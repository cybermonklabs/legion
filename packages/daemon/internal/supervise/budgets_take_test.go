package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Three refused adoptions of the task's take — each offered again at the next sweep — retire the
// pane and relaunch the same session; the second time the budget runs out, the retirement is
// terminal.
func TestTakeRefusedAdoptionsRetireAndRelaunchThenFail(t *testing.T) {
	h := newTakeHarness(t)
	h.reach(StateReady)
	retiring := h.locator()
	refuseAdoptions(h)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	h.observe(runtime.Alive)
	h.wantBudgets(Budgets{PromptFailures: 2})
	h.wantPrompts(0)

	h.observe(runtime.Alive)

	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != retiring {
		t.Errorf("suspended %+v, want the pane whose adoptions were refused", suspend.Locator)
	}
	resume := h.wantCalls("Resume", 1)[0]
	if resume.Previous == nil || *resume.Previous != retiring || resume.Spec.ResumeSessionFile != sessionFile {
		t.Errorf("relaunched %+v after %+v, want the same session after the retired pane", resume.Spec, resume.Previous)
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{PromptRetires: 1})
	if queued := h.pending(); queued.Task != "the task" || queued.taken() {
		t.Fatalf("pending %+v, want the task still untaken", queued)
	}

	h.relaunched() // the relaunched worker's take, refused again
	h.observe(runtime.Alive)
	h.observe(runtime.Alive)

	h.wantState(StateFailed)
	h.wantBudgets(Budgets{PromptFailures: 3, PromptRetires: 2})
	h.wantCalls("Suspend", 2)
	h.wantCalls("Resume", 1)
	h.wantCalls("AdoptWorkingCopy", 6)
	if h.pending().Task != "the task" {
		t.Errorf("pending %+v, want the untaken task kept on the failed claim", h.pending())
	}
}

// A take resets no budget: the refused adoptions before it and the retirement they made stand
// until the take's own turn starts, and that start puts both prompt budgets back to zero, in
// memory and in the store (R5).
func TestTakeResetsNoBudgetAndItsTurnStartResetsBoth(t *testing.T) {
	h := newTakeHarness(t)
	h.reach(StateReady)
	refuseAdoptions(h)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
	h.observe(runtime.Alive)
	h.observe(runtime.Alive) // the third charge: the retirement
	h.relaunched()           // the relaunched worker's take, refused once more
	h.wantBudgets(Budgets{PromptFailures: 1, PromptRetires: 1})

	h.rt.FailAdoptWorkingCopy(nil)
	h.observe(runtime.Alive)
	if p := h.pending(); !p.awaitsStart() {
		t.Fatalf("pending %+v, want the take the sweep offered accepted", p)
	}
	h.wantBudgets(Budgets{PromptFailures: 1, PromptRetires: 1})

	h.must(StreamTurnStart{Claim: testToken})

	h.wantBudgets(Budgets{})
	if got := h.store.load(testToken).Budgets; got != (Budgets{}) {
		t.Errorf("stored budgets %+v, want the reset persisted", got)
	}
}
