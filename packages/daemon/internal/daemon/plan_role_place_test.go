package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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
	read := planRoleOf(st).withOpenPlans(st)
	apps := roleApps(read)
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

	w.expectPlanAgents(snapshot, nil)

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
	if role, found, err := read.of(ctx, custodyTestIssue, "checker"); err != nil || !found || role.Prompt != "Check the error messages." || role.Model != "a-model" {
		t.Errorf("the role checker is %+v, found %t, %v; want the text and the model of the selected plan", role, found, err)
	}

	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime = podRolesRuntime{Runtime: rt, podFacts: podFacts{lacks: map[claim.Role]string{"checker": "pod-1"}}}
	runner := w.newOutbox(nil, sup, nil, nil, false)
	if pod, made, err := runner.missingStartPodRole(ctx, record.Issue{Key: custodyTestIssue}, claim.Agent(claim.RoleImplementer), "checker"); err != nil || made != "" {
		t.Errorf("a start of checker in the implementer's place waits for %q, %q, %v; want no wait, because the pod has that place", pod, made, err)
	}

	snapshot.Open = false
	w.expectPlanAgents(snapshot, nil)
	unknown(custodyTestIssue, "checker")
	unknown("LEGION-77", "scout")
}

func TestAPlansRoleGivesNoAgentAnotherRolesPermissions(t *testing.T) {
	t.Parallel()
	const team = "LEGION-77"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	w := &workflowRuntime{bootStore: st}
	defined := func(role string, typ stepplan.Type) dispatch.WorkflowTask {
		return dispatch.WorkflowTask{ID: role, Role: role, Type: string(typ), Model: "a-model", RolePrompt: new("Do it.")}
	}
	repository := func(_ context.Context, _ string, names []string) ([]stepplan.PlanRole, map[string]stepplan.Refusal, error) {
		if names[0] != "checker" {
			return nil, nil, nil
		}
		return []stepplan.PlanRole{{Name: "checker", Type: stepplan.TypeReview, Model: "a-model", Prompt: "The repository's text."}}, nil, nil
	}
	apps := roleApps(planRoleOf(st).withRepositoryRoles("legion", stepplan.Deployment{Models: []string{"a-model"}}, repository).withOpenPlans(st))
	want := func(when, issue string, role claim.Role, want appauth.AppRole) {
		t.Helper()
		if app, err := apps.Of(ctx, issue, role); app != want || (err != nil) != (want == "") {
			t.Errorf("%s: the App of %s on %s is %q, %v; want %q", when, role, issue, app, err, want)
		}
	}
	borrowed := func(source string, tasks ...dispatch.WorkflowTask) {
		snapshot := dispatch.WorkflowSnapshot{Issue: source, Project: "LEGION", Open: true}
		for _, task := range tasks {
			snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: source + task.ID, TaskKey: task.ID, Current: true, TeamIssue: team, Definition: task})
		}
		w.expectPlanAgents(snapshot, nil)
	}

	borrowed("LEGION-80", defined("checker", stepplan.TypeImplementation), defined("scout", stepplan.TypeReview))
	want("a borrowed task has a name of the repository's role", team, "checker", appauth.Review)
	want("one borrowed task defines the role", team, "scout", appauth.Review)
	borrowed("LEGION-81", defined("scout", stepplan.TypeImplementation))
	want("two borrowed tasks give the role different types", team, "scout", "")
	borrowed("LEGION-81")
	want("the second borrowed task is over", team, "scout", appauth.Review)

	ended := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
	earlier := dispatch.WorkflowAttempt{ID: "attempt-1", TaskKey: "look", Definition: defined("looker", stepplan.TypeReview),
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "session-1"}}}
	snapshot := dispatch.WorkflowSnapshot{Issue: team, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{earlier}}
	w.expectPlanAgents(snapshot, nil)
	want("the earlier agent of the role still runs", team, "looker", appauth.Review)
	snapshot.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{defined("looker", stepplan.TypeImplementation)}}
	w.expectPlanAgents(snapshot, nil)
	want("the plan gives the role of a running agent another type", team, "looker", "")
	snapshot.Attempts[0].Launches[0].EndedAt = &ended
	w.expectPlanAgents(snapshot, nil)
	want("the earlier agent has ended", team, "looker", appauth.Implement)
	snapshot.Plan = nil
	w.expectPlanAgents(snapshot, nil)
	want("no plan and no running agent has the role", team, "looker", "")

	fromFile := dispatch.WorkflowTask{ID: "audit", Role: "auditor"}
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: "attempt-2", TaskKey: "audit", Definition: fromFile,
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "session-2", RoleType: string(stepplan.TypeReview)}}}}
	w.expectPlanAgents(snapshot, nil)
	want("the file of a running agent's role is gone", team, "auditor", "")
	snapshot.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{defined("auditor", stepplan.TypeImplementation)}}
	w.expectPlanAgents(snapshot, nil)
	want("the plan gives another type to the role of an agent that started from a file", team, "auditor", "")
	snapshot.Attempts[0].Launches[0].RoleType = ""
	w.expectPlanAgents(snapshot, nil)
	want("nobody recorded the type of the agent that started from a file", team, "auditor", "")
	snapshot.Attempts[0].Launches[0].RoleType = string(stepplan.TypeReview)
	snapshot.Plan.Tasks[0] = defined("auditor", stepplan.TypeReview)
	w.expectPlanAgents(snapshot, nil)
	want("the plan gives the same type to the role of an agent that started from a file", team, "auditor", appauth.Review)
	snapshot.Plan.Tasks[0] = defined("auditor", stepplan.TypeImplementation)
	snapshot.Attempts[0].Launches[0].EndedAt = &ended
	w.expectPlanAgents(snapshot, nil)
	want("the agent that started from a file has ended", team, "auditor", appauth.Implement)

	silent := defined("silent", stepplan.TypeReview)
	silent.RolePrompt = new("")
	snapshot.Plan.Tasks[0] = silent
	w.expectPlanAgents(snapshot, nil)
	want("the plan gives the role no text", team, "silent", appauth.Review)
}
