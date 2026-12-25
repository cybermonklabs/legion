package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

type taskPlanRecorder struct {
	*statusRecorder
	current dispatch.WorkflowSnapshot
	writes  []dispatch.TaskPlanWrite
	refuse  error
}

func (r *taskPlanRecorder) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	r.reads = append(r.reads, "workflow:"+issue)
	snapshot := r.current
	snapshot.Issue = issue
	return snapshot, nil
}

func (r *taskPlanRecorder) PutTaskPlan(_ context.Context, issue, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	r.writes = append(r.writes, write)
	if r.refuse != nil {
		return dispatch.WorkflowPlan{}, r.refuse
	}
	selected := dispatch.WorkflowPlan{ID: id, Generation: int64(write.Generation), Source: write.Source, Group: write.Group}
	if write.PlanDocument != nil {
		selected.ArtifactID, selected.Version = &write.ArtifactID, &write.Version
	}
	for _, task := range write.Tasks {
		task.BlockID = "block-" + task.ID
		selected.Tasks = append(selected.Tasks, task)
	}
	r.current.Plan = &selected
	return selected, nil
}

func taskFormHarness(t *testing.T) (*harness, *taskPlanRecorder, liveClaim) {
	t.Helper()
	var plans *taskPlanRecorder
	h, _, statuses := newArchitectHarnessWith(t, nil, nil, func(opts *Options) {
		plans = &taskPlanRecorder{statusRecorder: opts.Dispatch.(*statusRecorder)}
		opts.Dispatch = plans
	})
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	statuses.documents = map[string]string{planDoc: "LEGION-208"}
	return h, plans, newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
}

func registerTaskForm(h *harness, grant string, version int, tasks []map[string]any, roles ...map[string]any) *httptest.ResponseRecorder {
	body := map[string]any{"grantId": grant, "issue": "LEGION-208", "artifactId": planDoc, "version": version, "tasks": tasks}
	if len(roles) > 0 {
		body["roles"] = roles
	}
	return h.request(http.MethodPost, "/legion/v1/plans/register", body, nil)
}

func documentReads(reads []string) []string {
	var documents []string
	for _, read := range reads {
		if !strings.HasPrefix(read, "workflow:") && read != "listing" && !strings.HasPrefix(read, "issue:") {
			documents = append(documents, read)
		}
	}
	return documents
}

func TestRegisterPlanSendsTheTaskFormItIsGivenAndReadsNoDocument(t *testing.T) {
	t.Parallel()
	h, plans, architect := taskFormHarness(t)
	prober := "Probe the change with the fuzz corpus."
	answer := registerTaskForm(h, architect.grant(t), 3, []map[string]any{
		{"id": "build", "role": "implementer", "needs": []string{}, "workspace": "worktree", "merges": true},
		{"id": "probe", "role": "prober", "needs": []string{"build"}, "attests": []string{"build"}},
		{"id": "port", "role": "porter", "type": "implementation", "model": "opus", "needs": []string{},
			"pullRequest": "https://github.com/acme/widgets/pull/12"},
		{"id": "join", "role": "joiner", "needs": []string{"build", "port"}},
	}, map[string]any{"name": "prober", "type": "testing", "model": "sonnet", "prompt": prober})
	if answer.Code != http.StatusOK {
		t.Fatalf("register_plan = %d %s, want 200", answer.Code, answer.Body)
	}
	if documents := documentReads(plans.reads); len(documents) != 0 {
		t.Fatalf("register_plan read Dispatch documents %v; it takes the task form from its request", documents)
	}
	if len(plans.writes) != 1 {
		t.Fatalf("register_plan wrote %d task plans, want 1", len(plans.writes))
	}
	write := plans.writes[0]
	if write.PlanDocument == nil || write.ArtifactID != planDoc || write.Version != 3 || write.Source != "owner" {
		t.Fatalf("the task plan names document %+v from source %q, want version 3 of %s from the owner", write.PlanDocument, write.Source, planDoc)
	}
	worktree, merges := "worktree", true
	want := []dispatch.WorkflowTask{
		{ID: "build", Role: "implementer", Type: "implementation", Needs: []string{}, Workspace: &worktree, Merges: &merges},
		{ID: "probe", Role: "prober", Type: "testing", Model: "sonnet", Needs: []string{"build"}, Attests: []string{"build"}, RolePrompt: &prober},
		{ID: "port", Role: "porter", Type: "implementation", Model: "opus", Needs: []string{}, Repository: "acme/widgets", PullRequest: 12},
		{ID: "join", Role: "joiner", Type: "joining", Needs: []string{"build", "port"}},
	}
	if !reflect.DeepEqual(write.Tasks, want) {
		t.Fatalf("the task plan's tasks = %+v, want %+v", write.Tasks, want)
	}
	var taken PlanRegisterResponse
	decodeInto(t, answer, &taken)
	if taken.Plan.Version != 3 || taken.Plan.Added == nil || !reflect.DeepEqual(*taken.Plan.Added, []string{"build", "probe", "port", "join"}) {
		t.Fatalf("register_plan answered %+v, want version 3 adding each task", taken.Plan)
	}

	answer = registerTaskForm(h, architect.grant(t), 4, []map[string]any{
		{"id": "build", "role": "implementer", "needs": []string{}},
		{"id": "docs", "role": "implementer", "needs": []string{}},
	})
	if answer.Code != http.StatusOK {
		t.Fatalf("register_plan of the later version = %d %s, want 200", answer.Code, answer.Body)
	}
	decodeInto(t, answer, &taken)
	if !reflect.DeepEqual(*taken.Plan.Added, []string{"docs"}) {
		t.Fatalf("the later version added %v, want [docs]", *taken.Plan.Added)
	}
	if documents := documentReads(plans.reads); len(documents) != 0 {
		t.Fatalf("register_plan of a later version read Dispatch documents %v", documents)
	}
}

func TestRegisterPlanTakesARequestsTypeOnlyForARoleNeitherLegionNorThePlanDefines(t *testing.T) {
	t.Parallel()
	h, plans, architect := taskFormHarness(t)
	answer := registerTaskForm(h, architect.grant(t), 3, []map[string]any{
		{"id": "test", "role": "tester", "type": "implementation", "needs": []string{}},
		{"id": "probe", "role": "prober", "type": "implementation", "needs": []string{}},
		{"id": "merge", "role": "merger", "type": "implementation", "needs": []string{}},
		{"id": "check", "role": "checker", "type": "review", "needs": []string{}},
	}, map[string]any{"name": "prober", "type": "testing", "prompt": "Probe the change."})
	if answer.Code != http.StatusOK || len(plans.writes) != 1 {
		t.Fatalf("register_plan = %d %s after %d plan writes, want 200 and one write", answer.Code, answer.Body, len(plans.writes))
	}
	got := make(map[string]string)
	for _, task := range plans.writes[0].Tasks {
		got[task.Role] = task.Type
	}
	want := map[string]string{"tester": "testing", "prober": "testing", "merger": "", "checker": "review"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the types the task plan sends = %v, want %v: Legion's and the plan's own types for their roles, and the request's type for a role neither defines (control: checker)", got, want)
	}
}

func TestRegisterPlanAnswersDispatchsRefusalOfTheTaskFormToTheArchitect(t *testing.T) {
	t.Parallel()
	mismatch := "task build's needs differ from its block in version 3 of the plan document: the block holds [spec], the plan holds []"
	for _, row := range []struct {
		name   string
		refuse error
		status int
		code   string
	}{
		{"Dispatch refuses a field that differs from its copy", &dispatch.Error{Status: http.StatusBadRequest, Code: "PLAN_INPUT", Message: mismatch}, http.StatusConflict, "PLAN_REFUSED"},
		{"control: Dispatch fails without a refusal", errors.New("connection reset"), http.StatusBadGateway, "DISPATCH_UNAVAILABLE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, plans, architect := taskFormHarness(t)
			plans.refuse = row.refuse
			answer := registerTaskForm(h, architect.grant(t), 3, []map[string]any{{"id": "build", "role": "implementer", "needs": []string{}}})
			if answer.Code != row.status {
				t.Fatalf("register_plan = %d %s, want %d", answer.Code, answer.Body, row.status)
			}
			var failure PlanRefusal
			decodeInto(t, answer, &failure)
			if failure.Code != row.code {
				t.Fatalf("register_plan's code = %q, want %q", failure.Code, row.code)
			}
			if row.code == "PLAN_REFUSED" && !reflect.DeepEqual(failure.Reasons, []PlanReason{{Reason: mismatch}}) {
				t.Fatalf("register_plan's reasons = %+v, want Dispatch's reason %q", failure.Reasons, mismatch)
			}
		})
	}
}

func TestRegisterPlanRefusesTwoModelsForOneAgent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		first, second string
		models        string
	}{
		{name: "two models for one agent", first: "opus", second: "sonnet", models: "opus and sonnet"},
		{name: "a model and the default model for one agent", first: "opus", models: "opus and the default model"},
		{name: "the default model and a model for one agent", second: "sonnet", models: "the default model and sonnet"},
		{name: "control: one model for one agent", first: "opus", second: "opus"},
		{name: "control: the default model for both tasks of one agent"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, plans, architect := taskFormHarness(t)
			task := func(id, model string) map[string]any {
				task := map[string]any{"id": id, "role": "implementer", "agent": "pair", "needs": []string{}}
				if model != "" {
					task["model"] = model
				}
				return task
			}
			answer := registerTaskForm(h, architect.grant(t), 3, []map[string]any{task("build", row.first), task("port", row.second)})
			status := http.StatusOK
			if row.models != "" {
				status = http.StatusConflict
			}
			if answer.Code != status {
				t.Fatalf("register_plan = %d %s, want %d", answer.Code, answer.Body, status)
			}
			if status != http.StatusConflict {
				return
			}
			var refusal PlanRefusal
			decodeInto(t, answer, &refusal)
			want := []PlanReason{{Task: "port", Reason: "tasks build and port name the agent pair on the models " + row.models + ", and one agent runs on one model"}}
			if !reflect.DeepEqual(refusal.Reasons, want) || len(plans.writes) != 0 {
				t.Fatalf("refusal %+v after %d plan writes, want %+v and no write", refusal.Reasons, len(plans.writes), want)
			}
		})
	}
}

func TestRegisterPlanCountsTheRefusalsItLeavesOut(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refused int
		counted string
	}{
		{name: "more refused tasks than an answer names", refused: plan.MostReasons + 7,
			counted: fmt.Sprintf("Legion leaves out 7 more of the tasks it refuses: this answer names the first %d.", plan.MostReasons)},
		{name: "control: as many refused tasks as an answer names", refused: plan.MostReasons},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, plans, architect := taskFormHarness(t)
			tasks := make([]map[string]any, row.refused)
			for i := range tasks {
				tasks[i] = map[string]any{"id": fmt.Sprintf("port-%d", i), "role": "implementer", "needs": []string{}, "pullRequest": "https://example.com/acme/widgets/pull/12"}
			}
			answer := registerTaskForm(h, architect.grant(t), 3, tasks)
			if answer.Code != http.StatusConflict || len(plans.writes) != 0 {
				t.Fatalf("register_plan = %d %s after %d plan writes, want 409 and no write", answer.Code, answer.Body, len(plans.writes))
			}
			var refusal PlanRefusal
			decodeInto(t, answer, &refusal)
			named := min(row.refused, plan.MostReasons)
			want := len(refusal.Reasons) == named
			if row.counted != "" {
				want = len(refusal.Reasons) == named+1 && refusal.Reasons[named] == PlanReason{Reason: row.counted}
			}
			if !want || refusal.Reasons[named-1].Task != fmt.Sprintf("port-%d", named-1) {
				t.Fatalf("register_plan refused %d tasks with %d reasons, last %+v; want the first %d named and, past them, %q",
					row.refused, len(refusal.Reasons), refusal.Reasons[len(refusal.Reasons)-1], named, row.counted)
			}
		})
	}
}

func TestRegisterPlanRefusesARequestWithoutTasks(t *testing.T) {
	t.Parallel()
	h, plans, architect := taskFormHarness(t)
	answer := h.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
		"grantId": architect.grant(t), "issue": "LEGION-208", "artifactId": planDoc, "version": 3,
	}, nil)
	if answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), "INVALID_TASKS") {
		t.Fatalf("register_plan without tasks = %d %s, want 400 INVALID_TASKS", answer.Code, answer.Body)
	}
	if documents := documentReads(plans.reads); len(documents) != 0 || len(plans.writes) != 0 {
		t.Fatalf("a request without tasks read documents %v and wrote %d plans", documents, len(plans.writes))
	}
}
