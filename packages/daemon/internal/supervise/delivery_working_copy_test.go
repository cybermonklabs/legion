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
				t.Fatalf("the tester's publish asked the runtime %v, want nothing", asked)
			}
			if asked := implementer.rt.Methods()[implementerAsked:]; len(asked) != 0 {
				t.Fatalf("the tester's send asked the implementer's runtime %v, want nothing", asked)
			}
			implementer.wantPrompts(1)
			implementer.wantState(StateWorking)
		})
	}
}

// A task is published as queued. Neither a phase task of either branch nor a delivery of no
// phase asks the runtime to write a working copy.
func TestAPhaseOrOtherTaskDeliveryAsksTheRuntimeForNothing(t *testing.T) {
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
				t.Fatalf("the publish asked the runtime %v, want nothing", asked)
			}
			if sent := h.wantPrompts(1)[0]; sent.Message != tc.deliver.Task {
				t.Fatalf("sent %q, want the task as it was queued, %q", sent.Message, tc.deliver.Task)
			}
		})
	}
}

// Re-registering with the current contract releases a legacy plugin round. The publication
// reaches a ready claim without starting a turn; only its card can take it.
func TestReregisterReleasingAPluginRoundPublishesTheHeldTask(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	h.openUpdate(PluginRoundPrefix+"24", "plugin drift")
	h.signalUpdate("c0ffee")
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5})
	h.wantPrompts(0)

	h.must(RequestRegister{
		Claim: testToken, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract,
	})

	if sent := h.wantPrompts(1)[0]; sent.Message != "implement the plan" {
		t.Fatalf("published %+v, want the held phase task", sent)
	}
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the task untaken before its card", p)
	}
	h.take()
	h.wantState(StateWorking)
}
