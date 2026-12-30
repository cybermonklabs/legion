package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (rig taskWorkflowRig) planCustody(t *testing.T) *workflowstore.TaskSlot {
	t.Helper()
	custody := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the plan's custody",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK)).PlanCustody
	if custody == nil {
		t.Fatalf("%s has no plan custody", rig.issue.Key)
	}
	return custody
}

func (rig taskWorkflowRig) selectPlan(t *testing.T, caller tourCaller, attempt string, tasks ...map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"source": "default", "generation": 1, "tasks": tasks}
	if attempt != "" {
		body["plan_attempt"], body["architect_session"] = attempt, "session-architect"
	}
	return rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), caller, body)
}

func TestThePlanHolderOfAPrivateProjectSelectsItsPlan(t *testing.T) {
	t.Parallel()
	work, next := map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "next", "role": "tester"}
	t.Run("the issue's own daemon", func(t *testing.T) {
		t.Parallel()
		rig := newTaskWorkflowRig(t)
		activateTaskTeam(t, rig)
		attempt := rig.planCustody(t).Attempt
		wantStatus(t, "select the plan while its project is public", rig.selectPlan(t, rig.daemon, attempt, work), http.StatusOK)
		makeProjectPrivateTo(t, rig.database, rig.served.deps.Events, legionProjectOf(rig.issue.Key), "bob")
		wantStatus(t, "select the next plan of the private project", rig.selectPlan(t, rig.daemon, attempt, work, next), http.StatusOK)
		wantStatus(t, "refuse an attempt that does not hold the plan", rig.selectPlan(t, rig.daemon, uuid.NewString(), work), http.StatusConflict)
	})
	t.Run("the daemon of the team that took the plan", func(t *testing.T) {
		t.Parallel()
		source := newTaskWorkflowRig(t)
		setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
		source.setPlan(t, work)
		holder, team := activeTaskTeam(t, source.routeTour)
		other, _ := activeTaskTeam(t, source.routeTour)
		grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the source's plan task", source.call(t, http.MethodPost, "/tasks/@plan/take", holder.daemon,
			outsideTaskTakeBody(holder.issue.Key, team, source.planCustody(t).ReadinessRevision, "acme/source", "planner")), http.StatusOK))
		wantStatus(t, "select the source's plan while the team's project is public", source.selectPlan(t, holder.daemon, grant.Attempt, work), http.StatusOK)
		makeProjectPrivateTo(t, source.database, source.served.deps.Events, legionProjectOf(holder.issue.Key), "bob")
		wantStatus(t, "select the source's next plan from the team's private project", source.selectPlan(t, holder.daemon, grant.Attempt, work, next), http.StatusOK)
		wantStatus(t, "refuse a daemon that does not hold the plan", source.selectPlan(t, other.daemon, grant.Attempt, work), http.StatusForbidden)
	})
	t.Run("the holder of an imported plan whose text changed", func(t *testing.T) {
		t.Parallel()
		rig := newTaskWorkflowRig(t)
		const oldText, newText = "Build the parser.", "Build the parser and explain the grammar."
		document := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#build steps=\"implementer\"}\n"+oldText+"\n:::\n")
		editToVersion(t, rig.handler, document.ID, 2, map[string]any{"op": "replace", "find": oldText, "with": newText})
		team := activateTaskTeam(t, rig)
		attempt := rig.planCustody(t).Attempt
		planID, importID := uuid.NewString(), uuid.NewString()
		checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, map[string]any{
			"import_id": importID,
			"plan": map[string]any{"id": planID, "source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
				"tasks": []map[string]any{{"id": "build", "role": "implementer", "text": oldText, "merges": false}}},
			"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true,
				"launches": []map[string]any{{"number": 1, "session": rig.worker(t, "session-retained-implementer").Token, "binding_id": uuid.NewString(),
					"placement": map[string]any{"workspace": "issue", "place_key": "default/build"}}}}},
		}), importID, planID, 1)
		makeProjectPrivateTo(t, rig.database, rig.served.deps.Events, legionProjectOf(rig.issue.Key), "bob")
		selectText := func(attempt string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodPut, "/plans/"+planID, rig.daemon, map[string]any{
				"source": "owner", "plan_group": "owner", "generation": 1, "tasks": []any{}, "artifact_id": document.ID, "previous_version": 1, "version": 2,
				"plan_attempt": attempt, "architect_session": "session-architect",
			})
		}
		wantStatus(t, "refuse an attempt that does not hold the plan", selectText(uuid.NewString()), http.StatusConflict)
		selected := decodeBody[model.PlanRecord](t, wantStatus(t, "select the new text of the private project's plan", selectText(attempt), http.StatusOK))
		if selected.Version == nil || *selected.Version != 2 || len(selected.Tasks) != 1 || selected.Tasks[0].Text != newText {
			t.Errorf("the holder selected %+v, want version 2 with the text %q", selected, newText)
		}
	})
}

func TestAPlanOfAPrivateProjectBindsNoPullRequestOfOtherWork(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	check := map[string]any{"id": "check", "role": "reviewer", "pull_request": 73}
	bound := func(t *testing.T, rig taskWorkflowRig) string {
		t.Helper()
		var issue string
		if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(issue_key, ','), '') from workflow_task_pull_requests where repo = $1 and number = 73`, repo).Scan(&issue); err != nil {
			t.Fatal(err)
		}
		return issue
	}
	refuse := func(t *testing.T, rig taskWorkflowRig, want, hidden string) {
		t.Helper()
		before := bound(t, rig)
		answer := wantStatus(t, "refuse the other work's pull request", rig.selectPlan(t, rig.daemon, "", check), http.StatusBadRequest).Body.String()
		if !strings.Contains(answer, want) || hidden != "" && strings.Contains(answer, hidden) {
			t.Errorf("the refusal is %s, want %q and no %q", answer, want, hidden)
		}
		if after := bound(t, rig); after != before {
			t.Errorf("the refused plan moved the pull request from %q to %q", before, after)
		}
	}
	second := func(t *testing.T, rig taskWorkflowRig, project string) taskWorkflowRig {
		t.Helper()
		other := rig
		other.issue = tourIssue{Key: createProjectIssue(t, rig.handler, project, "Other work of the repository", "Its scope")}
		return other
	}
	t.Run("a pull request bound in the same private project names its task", func(t *testing.T) {
		t.Parallel()
		rig := newTaskWorkflowRig(t)
		project := legionProjectOf(rig.issue.Key)
		rig.serveRepositoryRead(repo)
		setDefaultRepository(t, rig.handler, project, repo)
		serveOriginalPull(t, rig, http.StatusOK, repo)
		other := second(t, rig, project)
		rig.setPlan(t, check)
		makeProjectPrivateTo(t, rig.database, rig.served.deps.Events, project, "bob")
		refuse(t, other, "is already bound to task check in "+rig.issue.Key, "")
	})
	for _, test := range []struct {
		name    string
		project func(*testing.T, taskWorkflowRig) string
	}{
		{"a pull request that names an issue of the same private project", func(_ *testing.T, rig taskWorkflowRig) string { return legionProjectOf(rig.issue.Key) }},
		{"a pull request that names an issue of a hidden project", func(t *testing.T, rig taskWorkflowRig) string { return rig.project(t) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			rig.serveRepositoryRead(repo)
			project := test.project(t, rig)
			for _, each := range []string{legionProjectOf(rig.issue.Key), project} {
				setDefaultRepository(t, rig.handler, each, repo)
			}
			other := second(t, rig, project).issue.Key
			calls := serveOriginalPullWithBody(t, rig, http.StatusOK, repo, "Dispatch: "+other)
			makeProjectPrivateTo(t, rig.database, rig.served.deps.Events, project, "bob")
			refuse(t, rig, "already belongs to other work", other)
			if calls.Load() == 0 {
				t.Error("the plan never read the named pull request from GitHub, so its text decided nothing")
			}
		})
	}
}

func TestATerminalPullRequestBoundByAPlanTellsAHiddenDependentOfItsInput(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.serveRepositoryRead(closeRepo)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), closeRepo)
	input, dependent := rig.routeTour.issue(t).Key, rig.routeTour.issue(t).Key
	wantStatus(t, "block the dependent by the input alone", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+dependent,
		map[string]any{"status": "todo", "blocked_by": []string{input}}, "alice"), http.StatusOK)
	seedExec(t, rig.database, "the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, closeRepo, headCommit)
	seedJoinedPulls(t, rig.database, input, nil, true)
	finishJoinedPull(t, rig.database)
	for _, hidden := range []string{input, dependent} {
		makeProjectPrivateTo(t, rig.database, rig.served.deps.Events, legionProjectOf(hidden), "bob")
		wantStatus(t, "hide "+hidden+" from the daemon that writes the plan", rig.serve(rig.request(t, apiRoute{routeRow: routeRow{
			Method: http.MethodGet, Pattern: "/api/v2/issues/" + hidden}}, tourRequest{As: rig.daemon}, "")), http.StatusNotFound)
	}
	after := eventHead(t, rig.database)
	answer := wantStatus(t, "bind the terminal pull request", rig.selectPlan(t, rig.daemon, "",
		map[string]any{"id": "check", "role": "reviewer", "pull_request": 1360}), http.StatusOK).Body.String()
	for _, hidden := range []string{input, dependent} {
		if strings.Contains(answer, hidden) {
			t.Errorf("the plan's answer names the hidden %s: %s", hidden, answer)
		}
	}
	dependencyEventAfter(t, rig.routeTour, rig.issue.Key, delivery.FinalizedEventType, after)
	dependencyEventAfter(t, rig.routeTour, dependent, model.IssueEligibilityChangedEventType, after)
}
