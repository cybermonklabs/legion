package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

// TestTheProductionCheckOfATestedMergeStartsUnderItsTestersClaim reads the workflow as Dispatch
// serves it after two protected merges: one attested by its own tester, whose production check
// names that tester's agent, and one only reviewed, whose production check names no agent. The
// first production check runs under the tester's worker claim, so it reaches the session that
// tested the delivery. The second gets a claim of its own, neither the reviewer's nor the tester's.
func TestTheProductionCheckOfATestedMergeStartsUnderItsTestersClaim(t *testing.T) {
	t.Parallel()
	const project, issue, plan = "legion", "LEG-1", "plan-1"
	reported := func(agent string) ([]dispatch.WorkflowLaunch, *report.Receipt) {
		return []dispatch.WorkflowLaunch{{Number: 1, Session: "session-" + agent, Agent: agent}}, &report.Receipt{Launch: 1}
	}
	attempt := func(id, key string, definition dispatch.WorkflowTask, inputs []dispatch.WorkflowInput) dispatch.WorkflowAttempt {
		a := dispatch.WorkflowAttempt{ID: id, TaskKey: key, PlanID: plan, Definition: definition, Inputs: inputs}
		if definition.Agent != "" {
			a.Launches, a.Report = reported(definition.Agent)
		}
		return a
	}
	tested := attempt("work-tested", "default/tested",
		dispatch.WorkflowTask{ID: "tested", Role: "implementer", Agent: "implement-tested"}, nil)
	tester := attempt("check-tested", "default/test-tested",
		dispatch.WorkflowTask{ID: "test-tested", Role: "tester", Agent: "test-tested", Attests: []string{"tested"}},
		[]dispatch.WorkflowInput{{Attempt: tested.ID, Attests: true}})
	reviewed := attempt("work-reviewed", "default/reviewed",
		dispatch.WorkflowTask{ID: "reviewed", Role: "implementer", Agent: "implement-reviewed"}, nil)
	reviewer := attempt("check-reviewed", "default/review-reviewed",
		dispatch.WorkflowTask{ID: "review-reviewed", Role: "reviewer", Agent: "review-reviewed", Attests: []string{"reviewed"}},
		[]dispatch.WorkflowInput{{Attempt: reviewed.ID, Attests: true}})
	// Dispatch gives a generated production check its delivery as an input that attests nothing.
	testedProduction := attempt("production-tested", "generated/production/1/default/tested",
		dispatch.WorkflowTask{ID: "generated/production/1/default/tested", Role: "tester", Type: "production", Agent: "test-tested"},
		[]dispatch.WorkflowInput{{Attempt: tested.ID}})
	testedProduction.Launches, testedProduction.Report = nil, nil
	reviewedProduction := attempt("production-reviewed", "generated/production/1/default/reviewed",
		dispatch.WorkflowTask{ID: "generated/production/1/default/reviewed", Role: "tester", Type: "production"},
		[]dispatch.WorkflowInput{{Attempt: reviewed.ID}})
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Plan: &dispatch.WorkflowPlan{ID: plan},
		Attempts: []dispatch.WorkflowAttempt{tested, tester, reviewed, reviewer, testedProduction, reviewedProduction}}

	worker := func(a dispatch.WorkflowAttempt) claim.Token {
		t.Helper()
		token, err := claim.AgentToken(project, issue, claim.Agent(taskAgentKey(snapshot, a)))
		if err != nil {
			t.Fatalf("the worker claim of %s: %v", a.TaskKey, err)
		}
		return token
	}
	if got, want := worker(testedProduction), worker(tester); got != want {
		t.Errorf("the production check of the tested merge runs as %s (agent key %q), want its tester's worker %s",
			got, taskAgentKey(snapshot, testedProduction), want)
	}
	fresh := worker(reviewedProduction)
	if fresh == worker(reviewer) || fresh == worker(tester) || fresh == worker(reviewed) {
		t.Errorf("the production check of the reviewed merge runs as %s (agent key %q), want a fresh tester",
			fresh, taskAgentKey(snapshot, reviewedProduction))
	}
}
