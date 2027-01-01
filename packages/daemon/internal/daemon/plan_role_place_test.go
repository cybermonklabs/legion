package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheAppOfARoleThatAPlanDefinesIsKnownOutsideItsTasksOwnLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	w := &workflowRuntime{bootStore: st}
	defined := func(id, role string, typ stepplan.Type, prompt string) dispatch.WorkflowTask {
		return dispatch.WorkflowTask{ID: id, Role: role, Type: string(typ), Model: "a-model", RolePrompt: new(prompt)}
	}
	check := defined("check", "checker", stepplan.TypeReview, "Check the error messages.")
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{check, {ID: "work", Role: "implementer"}, {ID: "probe", Role: "prober"}, {ID: "scan", Role: "scanner"}}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "check", Key: "plan-1/check", Role: "checker"},
			{ID: "port", Key: "port", Role: "porter", Attempt: "attempt-port"},
			{ID: "away", Key: "away", Role: "scout", Attempt: "attempt-away"}},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "attempt-old", TaskKey: "plan-1/check", Definition: defined("check", "checker", stepplan.TypeTesting, "An earlier text.")},
			{ID: "attempt-scan", TaskKey: "plan-1/scan", Definition: defined("scan", "scanner", stepplan.TypeReview, "An earlier plan's text.")},
			{ID: "attempt-port-1", TaskKey: "port", Definition: defined("port", "porter", stepplan.TypeReview, "Look at it.")},
			{ID: "attempt-port", TaskKey: "port", Current: true, Definition: defined("port", "porter", stepplan.TypeImplementation, "Port it.")},
			{ID: "attempt-away", TaskKey: "away", Current: true, TeamIssue: "LEGION-77", Definition: defined("away", "scout", stepplan.TypeReview, "Look around.")}}}
	apps := roleApps(planRoleOf(st))
	known := func(issue string, role claim.Role, want appauth.AppRole) {
		t.Helper()
		if app, err := apps.Of(ctx, issue, role); err != nil || app != want {
			t.Errorf("the App of %s on %s is %v, %v; want %v", role, issue, app, err, want)
		}
	}
	unknown := func(issue string, role claim.Role) {
		t.Helper()
		if app, err := apps.Of(ctx, issue, role); err == nil {
			t.Errorf("the App of %s on %s is %v, want none for a role that nothing defines there", role, issue, app)
		}
	}
	unknown(custodyTestIssue, "checker")

	w.expectPlanAgents(snapshot)

	known(custodyTestIssue, "checker", appauth.Review)
	known(custodyTestIssue, "porter", appauth.Implement)
	known("LEGION-77", "scout", appauth.Review)
	unknown(custodyTestIssue, "scout")
	unknown("LEGION-77", "checker")
	unknown(custodyTestIssue, "prober")
	unknown(custodyTestIssue, "scanner")
	agents, err := st.PlanAgents(ctx, "legion", custodyTestIssue)
	if err != nil {
		t.Fatal(err)
	}
	for agent, role := range agents {
		if _, err := apps.Of(ctx, custodyTestIssue, role); err != nil {
			t.Errorf("the next pod has no place for %s, an agent of the plan: %v", agent, err)
		}
	}
	if len(agents) != 2 {
		t.Errorf("the plan has the agents %v, want the one of checker and the one of porter", agents)
	}
	if role, found, err := planRoleOf(st).of(ctx, custodyTestIssue, "checker"); err != nil || !found || role.Prompt != "Check the error messages." || role.Model != "a-model" {
		t.Errorf("the role checker is %+v, found %t, %v; want the text and the model of the selected plan", role, found, err)
	}

	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime = podRolesRuntime{Runtime: rt, podFacts: podFacts{lacks: map[claim.Role]string{"checker": "pod-1"}}}
	runner := w.newOutbox(nil, sup, nil, nil, false)
	if pod, made, err := runner.missingStartPodRole(ctx, record.Issue{Key: custodyTestIssue}, claim.Agent(claim.RoleImplementer), "checker"); err != nil || made != "" {
		t.Errorf("a start of checker in the implementer's place waits for %q, %q, %v; want no wait, because the pod has that place", pod, made, err)
	}

	snapshot.Open = false
	w.expectPlanAgents(snapshot)
	unknown(custodyTestIssue, "checker")
	unknown("LEGION-77", "scout")
}
