package supervise

import (
	"testing"
)

// The same crash before the take's turn started, with the take's answer lost on the way: the worker
// sends the same take again to the restarted daemon, which answers it from the record with the
// same text, and applies nothing of the take a second time — no write, no second telling of the
// workflow, no change of the take the record holds (departure 7 of dispatch://INFRA-2811).
func TestTakeRepeatedAfterARestartIsAnsweredTheSameAndRecordsNothing(t *testing.T) {
	confirmed := 0
	h := newTakeHarnessOf(t, queuedClaim(), func(d *Deps) { d.TaskConfirmed = func(Claim) { confirmed++ } })
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	first := h.wantPrompts(1)[0]
	value, _ := h.taskValues().value(testToken)

	h.restart()
	before, puts := h.store.load(testToken), len(h.store.history())

	answer, err := h.takeValue(value)
	if err != nil || answer.Outcome != TakeOutcomeAccepted || answer.Text != first.Message {
		t.Fatalf("the take sent again after the restart = %+v, %v, want it accepted with the text %q", answer, err, first.Message)
	}
	if got := len(h.store.history()); got != puts {
		t.Errorf("the repeated take wrote the claim %d times, want none", got-puts)
	}
	if after := h.store.load(testToken); after.TaskTaken != before.TaskTaken || after.Pending == nil ||
		!after.Pending.ConfirmedAt.Equal(before.Pending.ConfirmedAt) || after.Pending.TakenText != before.Pending.TakenText {
		t.Errorf("the stored claim moved from %+v to %+v, want the take the record holds untouched", before, after)
	}
	if confirmed != 1 {
		t.Errorf("the workflow was told %d times, want once: the repeated take tells nobody", confirmed)
	}
	h.wantState(StateReady)
}
