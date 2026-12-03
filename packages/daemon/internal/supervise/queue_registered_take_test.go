package supervise

import (
	"strings"
	"testing"
)

// A new task is numbered at its queue only while numbered delivery is on and either the claim's
// plugin takes tasks or no agent has registered on the claim yet; after a contract-0
// registration it stays a push row (task a of dispatch://INFRA-6222/artifact/plan-md, the
// approved update). A claim whose agent registered at contract 0 and whose idle pod was then
// released has had an agent register, so the task the workflow queues while it is suspended,
// which resumes it, gets no number and writes no value.
// The negative control is queuesTake numbering every gone claim at contract 0
// (IsGone(m.claim.State)), as 0316ef1d does: the task is numbered and its value written.
func TestATaskQueuedWhileAContractZeroAgentIsReleasedIsAPushRow(t *testing.T) {
	const id, text = "released-task", "the task queued while the agent's pod is released"
	h := newTakeHarnessOf(t, queuedClaim(), func(d *Deps) {
		d.NoPluginInstall = func(Claim) bool { return true }
	})
	h.reach(StateShimConnected)
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile})
	h.ready()
	h.wantState(StateReady)
	if got := h.claim().PluginContract; got != 0 {
		t.Fatalf("registered plugin contract = %d; want zero", got)
	}
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByReleased, Reason: "the issue's idle pod is released"})
	h.wantState(StateSuspended)

	h.must(RequestDeliver{Claim: h.token, ID: id, Task: text})

	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if p := c.Pending; p == nil || p.ID != id || p.Number != 0 || c.TaskWritten != 0 {
			t.Fatalf("pending = %+v, task written = %d; want unnumbered row %q and no task written after a contract-0 registration", p, c.TaskWritten, id)
		}
	}
	if written := h.taskValues().written(); len(written) != 0 {
		t.Fatalf("bucket writes = %v; want none for a claim whose agent registered at contract 0", written)
	}
}

// With numbered delivery off, a task queued before any agent registers on the claim is a push
// row (R1 of dispatch://INFRA-6222/spec): no number, nothing written, and the ready prompts it.
// A fresh spawn queues its task this way at every daemon start, so this is the path production
// takes at zero. The negative control is queuesTake without its TaskTakeContract != 0: the task
// is numbered at its queue and its value written.
func TestATaskQueuedBeforeRegistrationAtZeroIsAPushRow(t *testing.T) {
	const id, text = "first-task", "the task queued before launch"
	h := newTakeHarnessOf(t, queuedClaim(), func(d *Deps) { d.TaskTakeContract = 0 })

	h.must(RequestDeliver{Claim: h.token, ID: id, Task: text})

	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if p := c.Pending; p == nil || p.ID != id || p.Number != 0 || c.TaskWritten != 0 {
			t.Fatalf("pending = %+v, task written = %d; want unnumbered row %q and no task written at zero", p, c.TaskWritten, id)
		}
	}
	h.reach(StateReady)
	if got := h.harness.wantPrompts(1)[0]; got.DeliveryID != id || !strings.HasSuffix(got.Message, text) {
		t.Fatalf("prompt = %+v; want task %q pushed under %q", got, text, id)
	}
	if written, deleted := h.taskValues().written(), h.taskValues().deleted(); len(written) != 0 || len(deleted) != 0 {
		t.Fatalf("bucket writes = %v, deletes = %v; want none at zero", written, deleted)
	}
}
