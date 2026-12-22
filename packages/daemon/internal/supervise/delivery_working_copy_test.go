package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// twoClaimsOfOneIssue is the implementer (queuedClaim) and the tester (testerClaim) of one issue,
// LEGION-209, each a machine of its own with its own runtime and connection, both ready.
func twoClaimsOfOneIssue(t *testing.T) (implementer, tester *harness) {
	t.Helper()
	implementer = newHarness(t)
	implementer.restart()
	implementer.reach(StateReady)
	tester = newHarnessOf(t, testerClaim())
	tester.restart()
	tester.reach(StateReady)
	return implementer, tester
}

// A task send changes no working copy, so another claim of the same issue in a turn in the same
// branch holds nothing of it: the tester's phase task goes the moment it is queued, while the
// implementer is still in the turn of its own task in that branch, and the send asks the runtime
// for nothing, neither for the tester nor for the implementer. The implementer's files and its
// working-copy commit are its own turn's to change; the tester's role works in its copy in its own
// turn, from what its task says.
func TestATaskGoesAtOnceWhileAnotherClaimOfItsIssueIsInATurnInItsBranch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		branch string
	}{
		{name: "the issue's own branch"},
		{name: "a task's own branch", branch: "legion/LEGION-209.b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			implementer, tester := twoClaimsOfOneIssue(t)
			implementer.must(RequestDeliver{Claim: testToken, Task: "implement the task", Phase: phase.Implementing, Generation: 5, Branch: tc.branch})
			implementer.wantPrompts(1)
			implementer.must(StreamTurnStart{Claim: testToken})
			implementer.wantState(StateWorking)
			implementerAsked, testerAsked := len(implementer.rt.Methods()), len(tester.rt.Methods())

			tester.must(RequestDeliver{Claim: testerToken, Task: "test the task", Phase: phase.Testing, Generation: 5, Branch: tc.branch})

			if sent := tester.wantPrompts(1)[0]; sent.Message != "test the task" {
				t.Fatalf("the tester was sent %+v while the implementer's turn was open, want its task at once", sent)
			}
			if asked := tester.rt.Methods()[testerAsked:]; len(asked) != 0 {
				t.Fatalf("the tester's send asked the runtime %v, want nothing: the prompt is the whole send", asked)
			}
			if asked := implementer.rt.Methods()[implementerAsked:]; len(asked) != 0 {
				t.Fatalf("the tester's send asked the implementer's runtime %v, want nothing", asked)
			}
			implementer.wantPrompts(1)
			implementer.wantState(StateWorking)
		})
	}
}

// A task delivery changes no working copy: the send asks the runtime for nothing, and the prompt is
// the whole send, the task as it was queued. That holds for a phase task of the issue's own branch,
// for one of a task's own branch, whose copy its role makes in its own turn, and for a delivery of
// no phase.
func TestATaskDeliveryAsksTheRuntimeForNothingButThePrompt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		deliver RequestDeliver
	}{
		{name: "a phase task of the issue's own branch", deliver: RequestDeliver{Claim: testToken, Task: "implement the change", Phase: phase.Implementing, Generation: 5}},
		{name: "a phase task of a task's own branch", deliver: RequestDeliver{Claim: testToken, Task: "implement the change", Phase: phase.Implementing, Generation: 5, Branch: "legion/LEGION-209.b"}},
		{name: "a delivery of no phase", deliver: RequestDeliver{Claim: testToken, Task: "implement the change"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.restart()
			h.reach(StateReady)
			before := len(h.rt.Methods())

			h.must(tc.deliver)

			if asked := h.rt.Methods()[before:]; len(asked) != 0 {
				t.Fatalf("the delivery asked the runtime %v, want nothing: the prompt is the whole send", asked)
			}
			if sent := h.wantPrompts(1)[0]; sent.Message != tc.deliver.Task {
				t.Fatalf("sent %q, want the task as it was queued, %q", sent.Message, tc.deliver.Task)
			}
		})
	}
}

// Registering again on the daemon's current plugin contract ends a legacy plugin round and sends
// the phase task that round held back (reregister, endCurrentPluginRound, leaveRound, sendPending).
// An agent in a turn of its own answers that send busy, which records the claim working, so the
// reregister row moves the claim to working, one of its destinations; the end of that turn sends
// the task again.
func TestReregisterReleasingAPluginRoundRecordsABusyAgentWorking(t *testing.T) {
	h := newHarness(t)
	h.restart()
	h.reach(StateReady)

	round := PluginRoundPrefix + "24"
	h.openUpdate(round, "plugin drift")
	h.signalUpdate("c0ffee")
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5})
	h.wantPrompts(0)

	h.conn.SetStreaming(true)
	h.conn.FailPrompt(busyRefusal())
	h.must(RequestRegister{
		Claim: testToken, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract,
	})

	h.wantState(StateWorking)
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the task unconfirmed: the agent answered it busy", p)
	}

	h.conn.FailPrompt(nil)
	h.conn.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	prompts := h.prompts()
	if len(prompts) == 0 || prompts[len(prompts)-1].Message != "implement the plan" {
		t.Fatalf("sent %+v, want the phase task once the agent's turn ended", prompts)
	}
}
