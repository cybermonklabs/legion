package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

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
