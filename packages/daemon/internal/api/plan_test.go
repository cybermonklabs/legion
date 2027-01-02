package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func (r *statusRecorder) givePlan(artifactID string, version int, blocks ...dispatch.DocumentBlock) {
	r.plans[planVersion(artifactID, version)] = dispatch.DocumentVersion{ArtifactID: artifactID, IssueKey: r.documents[artifactID], Version: version, Blocks: blocks}
}

func (r *statusRecorder) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return r.dispatchTaskPlans().WorkflowSnapshot(ctx, issue)
}

func (r *statusRecorder) IssuePullRequests(ctx context.Context, issue string) ([]dispatch.IssuePullRequest, error) {
	return r.dispatchTaskPlans().IssuePullRequests(ctx, issue)
}

func (r *statusRecorder) creditedPulls(issue string) []dispatch.IssuePullRequest {
	if pulls, held := r.credited[issue]; held {
		return pulls
	}
	var pulls []dispatch.IssuePullRequest
	for _, pull := range r.workflows[issue].PullRequests {
		pulls = append(pulls, dispatch.IssuePullRequest{Repo: pull.Repository, Number: pull.Number, State: pull.State})
	}
	return pulls
}

func (r *statusRecorder) PutTaskPlan(ctx context.Context, issue, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return r.dispatchTaskPlans().PutTaskPlan(ctx, issue, id, write)
}

func (r *statusRecorder) dispatchTaskPlans() *dispatch.HTTPClient {
	return dispatch.New("http://dispatch.test", DaemonAPIVersion(), taskPlanRoutes{recorder: r})
}

type taskPlanRoutes struct{ recorder *statusRecorder }

func (d taskPlanRoutes) RoundTrip(r *http.Request) (*http.Response, error) {
	path, routed := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
	issue, operation, _ := strings.Cut(path, "/")
	id, writes := strings.CutPrefix(operation, "plans/")
	reads := r.Method == http.MethodGet && operation == "workflow"
	lists := r.Method == http.MethodGet && operation == "pull-requests"
	if !routed || !reads && !lists && (!writes || r.Method != http.MethodPut) {
		return nil, fmt.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
	}
	var answer any
	var err error
	shown, found := d.recorder.issues[issue]
	switch {
	case !found:
		err = &dispatch.Error{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND", Message: "no issue " + issue}
	case reads:
		snapshot := d.recorder.workflows[issue]
		snapshot.Issue, snapshot.Project, snapshot.Status, snapshot.Plan = issue, claim.ProjectOfKey(issue), shown.Status, d.recorder.taskPlans[issue]
		answer = snapshot
	case lists:
		answer = dispatchtest.Page(r.URL.Query(), d.recorder.creditedPulls(issue))
	default:
		var write dispatch.TaskPlanWrite
		defer r.Body.Close()
		if err := json.NewDecoder(r.Body).Decode(&write); err != nil {
			return nil, err
		}
		answer, err = d.recorder.selectDispatchTaskPlan(issue, id, write)
	}
	response := httptest.NewRecorder()
	response.Header().Set("Content-Type", "application/json")
	var refusal *dispatch.Error
	if errors.As(err, &refusal) {
		response.WriteHeader(refusal.Status)
		answer = Failure{Code: refusal.Code, Error: refusal.Message}
	} else if err != nil {
		return nil, err
	}
	if err := json.NewEncoder(response).Encode(answer); err != nil {
		return nil, err
	}
	return response.Result(), nil
}

func (r *statusRecorder) selectDispatchTaskPlan(issue, id string, write dispatch.TaskPlanWrite) (*dispatch.WorkflowPlan, error) {
	if err := taskPlanInput(write.Tasks); err != nil {
		return nil, err
	}
	selected := &dispatch.WorkflowPlan{ID: id, Generation: int64(write.Generation), Source: write.Source, Group: write.Group, Tasks: write.Tasks}
	if document := write.PlanDocument; document != nil {
		selected.ArtifactID, selected.Version = &document.ArtifactID, &document.Version
	}
	if held := r.taskPlans[issue]; held != nil && write.PreviousVersion != nil {
		selected.Tasks, selected.TextEditBaseVersion = held.Tasks, write.PreviousVersion
	}
	if r.taskPlans == nil {
		r.taskPlans = make(map[string]*dispatch.WorkflowPlan)
	}
	r.taskPlans[issue] = selected
	return selected, nil
}

func taskPlanInput(tasks []dispatch.WorkflowTask) error {
	refused := func(format string, args ...any) error {
		return &dispatch.Error{Status: http.StatusBadRequest, Code: "PLAN_INPUT", Message: fmt.Sprintf(format, args...)}
	}
	byID := make(map[string]dispatch.WorkflowTask, len(tasks))
	keys := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		key := task.BlockID
		if key == "" {
			key = "default/" + task.ID
		}
		if _, twice := byID[task.ID]; twice || task.ID == "" || keys[key] {
			return refused("task %q needs a valid, unique id and block identity", task.ID)
		}
		if task.Role == "" {
			return refused("task %s needs one role and no positional steps or attesters", task.ID)
		}
		byID[task.ID], keys[key] = task, true
	}
	visiting, visited := make(map[string]bool), make(map[string]bool)
	var visit func(dispatch.WorkflowTask) error
	visit = func(task dispatch.WorkflowTask) error {
		if visiting[task.ID] {
			return refused("task %s is in a cycle of dependencies", task.ID)
		}
		if visited[task.ID] {
			return nil
		}
		visiting[task.ID] = true
		for _, name := range slices.Concat(task.Needs, task.Attests) {
			if other, local := byID[name]; local {
				if err := visit(other); err != nil {
					return err
				}
			}
		}
		delete(visiting, task.ID)
		visited[task.ID] = true
		return nil
	}
	for _, task := range tasks {
		if err := visit(task); err != nil {
			return err
		}
	}
	return nil
}

var fuzzer = plan.PlanRole{Name: "fuzzer", Type: plan.TypeTesting, Model: "fuzz-model", Prompt: "# Fuzzer\n\nFuzz the parser.\n"}

func TestFilePinnedKeepsOnlyRepositoryRoles(t *testing.T) {
	t.Parallel()
	storedCritic := plan.PlanRole{Name: "critic", Type: plan.TypeTesting, Prompt: "Stored critic"}
	recorded := []plan.PlanRole{storedCritic, fuzzer}
	blocks := []plan.PlanRole{{Name: "critic", Type: plan.TypeTesting, Prompt: "Block critic"}}
	if got, want := filePinned(recorded, blocks), map[string]plan.PlanRole{"fuzzer": fuzzer}; !reflect.DeepEqual(got, want) {
		t.Fatalf("filePinned = %+v, want %+v", got, want)
	}
}

func TestRegisterPlanServesTaskRoleAgentAndModelFromTheirContract(t *testing.T) {
	t.Parallel()
	answer := PlanRegisterResponse{Plan: RegisteredPlan{Version: 1, Tasks: []RegisteredTask{
		{ID: "work", Role: "implementer", Agent: "deep", Model: "opus", Steps: []string{}},
	}}}
	for _, tc := range []struct {
		contract int
		want     string
	}{
		{entryNumber(taskPlanRegistrationContract) - 1, `{"plan":{"version":1,"tasks":[{"id":"work","steps":[]}]}}`},
		{DaemonAPIVersion(), `{"plan":{"version":1,"tasks":[{"id":"work","role":"implementer","agent":"deep","model":"opus","steps":[]}]}}`},
	} {
		shaped, _ := shapeAnswer(AnswerPlanRegister, answer, tc.contract, tc.contract)
		body, err := json.Marshal(shaped)
		if err != nil || string(body) != tc.want {
			t.Errorf("register_plan for contract %d = %s, %v, want %s", tc.contract, body, err, tc.want)
		}
	}
}
