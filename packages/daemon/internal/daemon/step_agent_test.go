package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestTheDaemonReadsAStepsAgentFromItsClaimsMachine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	w := &workflowRuntime{log: quietLogger()}
	tester := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	reviewer := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	if got := w.stepAgent(ctx, nil, tester); got != (workflow.StepAgent{}) {
		t.Fatalf("the agent read before attach = %+v, want nothing", got)
	}
	w.attach(&supervision{supervisor: sup, log: quietLogger()})
	supervised := func(token claim.Token, role claim.Role, session string, generation uint64) *supervise.Machine {
		t.Helper()
		machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
			Role: role, State: supervise.StateWorking, Session: session, Generation: generation})
		if err != nil {
			t.Fatalf("create the %s's claim: %v", role, err)
		}
		if got := machine.Claim().Generation; got != generation {
			t.Fatalf("the %s's claim is at generation %d, want %d", role, got, generation)
		}
		return admitted(t, machine)
	}
	answered := func(machine *supervise.Machine, token claim.Token, model string, generation uint64) {
		t.Helper()
		if err := machine.Handle(ctx, supervise.StreamAnswered{Claim: token, Model: model, Generation: generation}); err != nil {
			t.Fatalf("the answer of %s: %v", token, err)
		}
	}
	testerMachine := supervised(tester, claim.RoleTester, "ses_tester", 3)
	if got := w.stepAgent(ctx, nil, tester); got != (workflow.StepAgent{Session: "ses_tester"}) {
		t.Fatalf("the agent read before any answer = %+v, want its session and no model", got)
	}
	reviewerMachine := supervised(reviewer, claim.RoleReviewer, "ses_reviewer", 5)
	answered(testerMachine, tester, "second/tester-model", 3)
	answered(reviewerMachine, reviewer, "second/reviewer-model", 5)
	answered(testerMachine, tester, "second/not-the-testers-launch", 5)
	for token, want := range map[claim.Token]workflow.StepAgent{
		tester:   {Session: "ses_tester", Model: "second/tester-model"},
		reviewer: {Session: "ses_reviewer", Model: "second/reviewer-model"},
	} {
		if got := w.stepAgent(ctx, nil, token); got != want {
			t.Errorf("the agent read of %s after both answered = %+v, want its own session and model %+v", token, got, want)
		}
	}
	if got := w.stepAgent(ctx, nil, mustClaimToken(t, "LEGION-208", claim.RoleImplementer)); got != (workflow.StepAgent{}) {
		t.Fatalf("the agent read of a claim this daemon does not supervise = %+v, want nothing", got)
	}
}

func admitted(t *testing.T, machine *supervise.Machine) *supervise.Machine {
	t.Helper()
	if err := machine.HoldsItsSession(context.Background()); err != nil {
		t.Fatalf("hold the session of %s: %v", machine.Claim().Token, err)
	}
	return machine
}

func TestAnAnswerWithNoModelLeavesTheStepWithNone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	w := &workflowRuntime{log: quietLogger()}
	w.attach(&supervision{supervisor: sup, log: quietLogger()})
	planner := mustClaimToken(t, "LEGION-208", claim.RolePlanner)
	const generation = 3
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RolePlanner, State: supervise.StateWorking, Session: "ses_planner", Generation: generation})
	if err != nil {
		t.Fatalf("create the planner's claim: %v", err)
	}
	admitted(t, machine)
	answered := func(ev stream.Answered) {
		t.Helper()
		mapped, err := superviseEvent(ev)
		if err != nil {
			t.Fatalf("map %#v: %v", ev, err)
		}
		if err := machine.Handle(ctx, mapped); err != nil {
			t.Fatalf("the answer %#v: %v", ev, err)
		}
	}
	answered(stream.Answered{Claim: planner, Provider: "first", Model: "first-model", Generation: generation})
	if got := w.stepAgent(ctx, nil, planner); got != (workflow.StepAgent{Session: "ses_planner", Model: "first/first-model"}) {
		t.Fatalf("the agent read after the first answer = %+v, want its session and first/first-model", got)
	}
	answered(stream.Answered{Claim: planner, Generation: generation})
	if got := w.stepAgent(ctx, nil, planner); got != (workflow.StepAgent{Session: "ses_planner"}) {
		t.Fatalf("the agent read after an answer naming no model = %+v, want its session and no model: first/first-model did not answer last", got)
	}
}

func TestAStepsAgentLeavesOutTextOutsideTheForm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	w := &workflowRuntime{log: quietLogger()}
	w.attach(&supervision{supervisor: sup, log: quietLogger()})
	const generation = 3
	for i, tc := range []struct {
		name, session, model string
		want                 workflow.StepAgent
	}{
		{"both inside the form", "ses_planner_1", "first/first-model", workflow.StepAgent{Session: "ses_planner_1", Model: "first/first-model"}},
		{"a model with a newline", "ses_planner_2", "first/model\ndefault 9 step forged", workflow.StepAgent{Session: "ses_planner_2"}},
		{"a model with spaces", "ses_planner_3", "first/model with spaces", workflow.StepAgent{Session: "ses_planner_3"}},
		{"a model over the bound", "ses_planner_4", "first/" + strings.Repeat("m", 123), workflow.StepAgent{Session: "ses_planner_4"}},
		{"a session with a space", "ses planner", "first/first-model", workflow.StepAgent{Model: "first/first-model"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := fmt.Sprintf("LEGION-%d", 300+i)
			planner := mustClaimToken(t, issue, claim.RolePlanner)
			machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue, Issue: issue,
				Role: claim.RolePlanner, State: supervise.StateWorking, Session: tc.session, Generation: generation})
			if err != nil {
				t.Fatalf("create the planner's claim: %v", err)
			}
			admitted(t, machine)
			if err := machine.Handle(ctx, supervise.StreamAnswered{Claim: planner, Model: tc.model, Generation: generation}); err != nil {
				t.Fatalf("the answer of %s: %v", planner, err)
			}
			if got := w.stepAgent(ctx, nil, planner); got != tc.want {
				t.Fatalf("the agent read of session %q and model %q = %+v, want %+v", tc.session, tc.model, got, tc.want)
			}
		})
	}
}
