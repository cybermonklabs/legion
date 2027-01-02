package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	planDoc  = "6a1f0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80"
	childDoc = "7b2e1d4f-3c8e-4f6b-8d92-4e5f6a7b8c91"
)

func taskBlock(id, steps string) dispatch.DocumentBlock {
	attributes := map[string]string{}
	if steps != "" {
		attributes["steps"] = steps
	}
	return dispatch.DocumentBlock{ID: id, Type: plan.TaskBlockType, Attributes: attributes, Text: "Do the change."}
}

func planHarness(t *testing.T, adjust ...func(*Options)) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	h, facts, statuses := newArchitectHarnessGating(t, nil, nil, nil, adjust...)
	seedPlanIssue(t, h, statuses, "LEGION-208")
	return h, facts, statuses
}

func seedPlanIssue(t *testing.T, h *harness, statuses *statusRecorder, issue string) {
	t.Helper()
	seedIssueAt(t, h, issue, phase.Admitted)
	statuses.documents = map[string]string{planDoc: issue, childDoc: "LEGION-209"}
	statuses.approvals = map[string]dispatch.Approval{planDoc: {State: "none", LatestVersion: 9}, childDoc: {State: "none", LatestVersion: 3}}
	statuses.plans = map[string]dispatch.DocumentVersion{}
}

func planIssue(t *testing.T, h *harness, issue string) (*factRecorder, *statusRecorder) {
	t.Helper()
	statuses := &statusRecorder{issues: map[string]dispatch.Issue{issue: {Key: issue, LastSeq: 7}}}
	seedPlanIssue(t, h, statuses, issue)
	return &factRecorder{}, statuses
}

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

func registerPlan(h *harness, grant, issue, artifactID string, version int) *httptest.ResponseRecorder {
	return h.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
		"grantId": grant, "issue": issue, "artifactId": artifactID, "version": version,
	}, nil)
}

type taskRegistrationDispatch struct {
	*statusRecorder
	snapshot dispatch.WorkflowSnapshot
	writes   int
}

func (d *taskRegistrationDispatch) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return d.snapshot, nil
}

func (d *taskRegistrationDispatch) PutTaskPlan(_ context.Context, issue, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	if issue != d.snapshot.Issue {
		return dispatch.WorkflowPlan{}, fmt.Errorf("unexpected issue %s", issue)
	}
	if write.PlanDocument == nil {
		return dispatch.WorkflowPlan{}, errors.New("registration omitted the plan document")
	}
	d.writes++
	selected := dispatch.WorkflowPlan{
		ID: id, Generation: int64(write.Generation), Source: write.Source, Group: write.Group,
		ArtifactID: &write.PlanDocument.ArtifactID, Version: &write.PlanDocument.Version, Tasks: write.Tasks,
	}
	d.snapshot.Plan = &selected
	return selected, nil
}

func taskRegistrationHarness(t *testing.T, adjust ...func(*Options)) (*harness, *factRecorder, *taskRegistrationDispatch) {
	t.Helper()
	const issue = "LEGION-208"
	client := &taskRegistrationDispatch{snapshot: dispatch.WorkflowSnapshot{Issue: issue}}
	h, facts, statuses := newArchitectHarnessGating(t, nil, nil, nil, append([]func(*Options){func(options *Options) {
		options.Dispatch = client
		options.Deployment = plan.Deployment{Roles: plan.BuiltinRoles()}
	}}, adjust...)...)
	client.statusRecorder = statuses
	seedIssueAt(t, h, issue, phase.Admitted)
	statuses.documents = map[string]string{planDoc: issue}
	statuses.approvals = map[string]dispatch.Approval{planDoc: {State: "none", LatestVersion: 2, Slug: "plan-md"}}
	statuses.plans = map[string]dispatch.DocumentVersion{}
	return h, facts, client
}

func TestRegisterPlanReadsEachNeedAsTheTaskItNames(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	h, facts, client := taskRegistrationHarness(t)
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	build := dispatch.DocumentBlock{ID: "build", BlockID: "LEGION-208/plan-md#build@1", Type: plan.TaskBlockType,
		Attributes: map[string]string{"role": "implementer"}, Text: "Build the widget."}
	check := dispatch.DocumentBlock{ID: "check", BlockID: "LEGION-208/plan-md#check@1", Type: plan.TaskBlockType,
		Attributes: map[string]string{
			"role": "tester", "needs": "dispatch://LEGION-208/artifact/plan-md#b-build", "attests": "build",
		}, Text: "Test the widget."}
	client.givePlan(planDoc, 1, build, check)
	bad := check
	bad.Attributes = map[string]string{"role": "tester", "needs": "missing"}
	client.givePlan(planDoc, 2, build, bad)

	assertPlanRefused(t, registerPlan(h, grant, issue, planDoc, 2),
		PlanReason{Task: "check", Reason: "a task names a prerequisite or parent outside its selected plan"})
	if client.writes != 0 || client.snapshot.Plan != nil {
		t.Fatalf("a prerequisite outside the plan selected %+v", client.snapshot.Plan)
	}
	answer := registerPlan(h, grant, issue, planDoc, 1)
	if answer.Code != http.StatusOK {
		t.Fatalf("register task form = %d %s", answer.Code, answer.Body)
	}
	selected := client.snapshot.Plan
	wantTasks := []dispatch.WorkflowTask{
		{ID: "build", BlockID: "LEGION-208/plan-md#build@1", Role: "implementer", Type: "implementation", Needs: []string{}},
		{ID: "check", BlockID: "LEGION-208/plan-md#check@1", Role: "tester", Type: "testing", Needs: []string{"build"}, Attests: []string{"build"}},
	}
	if client.writes != 1 || selected == nil || selected.Generation != 1 || selected.Source != "owner" ||
		selected.ArtifactID == nil || *selected.ArtifactID != planDoc || selected.Version == nil || *selected.Version != 1 ||
		!reflect.DeepEqual(selected.Tasks, wantTasks) {
		t.Fatalf("Dispatch selected %+v, want version 1 with tasks %+v", selected, wantTasks)
	}
	body := answer.Body.String()
	var got PlanRegisterResponse
	decodeInto(t, answer, &got)
	if got.Plan.Version != 1 || got.Plan.Added == nil || !slices.Equal(*got.Plan.Added, []string{"build", "check"}) ||
		len(got.Plan.Tasks) != 2 {
		t.Fatalf("registration response = %+v, want the two selected tasks", got.Plan)
	}
	for i, task := range got.Plan.Tasks {
		if task.ID != wantTasks[i].ID || task.Role != wantTasks[i].Role || task.Steps == nil || len(task.Steps) != 0 ||
			task.Needs == nil || !slices.Equal(*task.Needs, wantTasks[i].Needs) {
			t.Errorf("registered task %d = %+v, want %s with role %s, steps: [] and needs %v. Response %s",
				i, task, wantTasks[i].ID, wantTasks[i].Role, wantTasks[i].Needs, body)
		}
	}
	assertNoPositionalRegistration(t, h, facts, issue)
}

func TestRegisterPlanReadsTheImportedVersionWithoutSelectingPositionalWork(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	h, facts, client := taskRegistrationHarness(t)
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	client.givePlan(planDoc, 1, taskBlock("change", "implementer reviewer"))
	client.givePlan(planDoc, 2, taskBlock("change", "implementer tester"))
	client.documents[childDoc] = issue
	client.approvals[childDoc] = dispatch.Approval{State: "none", LatestVersion: 1, Slug: "another-plan"}
	client.givePlan(childDoc, 1, taskBlock("change", "implementer reviewer"))
	refusal := PlanReason{Reason: "Give each runnable task one role and name its prerequisites in needs."}

	assertPlanRefused(t, registerPlan(h, grant, issue, planDoc, 1), refusal)
	if client.writes != 0 || client.snapshot.Plan != nil {
		t.Fatalf("fresh positional submission selected %+v", client.snapshot.Plan)
	}

	artifact, version := planDoc, 1
	imported := dispatch.WorkflowPlan{
		ID: "14e63de8-c579-4aba-8240-b741bafb856a", Generation: 1, Source: "owner", Group: "owner",
		ArtifactID: &artifact, Version: &version,
		Tasks: []dispatch.WorkflowTask{
			{ID: "change", Role: "implementer", Type: "implementation"},
			{ID: "change-reviewer", Role: "reviewer", Type: "review", Needs: []string{"change"}},
		},
	}
	client.snapshot.Plan = &imported
	answer := registerPlan(h, grant, issue, planDoc, 1)
	if answer.Code != http.StatusOK {
		t.Fatalf("read imported version = %d %s", answer.Code, answer.Body)
	}
	body := answer.Body.String()
	var got PlanRegisterResponse
	decodeInto(t, answer, &got)
	if got.Plan.Version != 1 || got.Plan.Added == nil || len(*got.Plan.Added) != 0 ||
		len(got.Plan.Tasks) != 1 || got.Plan.Tasks[0].ID != "change" || !slices.Equal(got.Plan.Tasks[0].Steps, []string{"implementer", "reviewer"}) {
		t.Fatalf("imported version response = %s, want the legacy task with both roles and no new tasks", body)
	}
	assertPlanRefused(t, registerPlan(h, grant, issue, planDoc, 2), refusal)
	assertPlanRefused(t, registerPlan(h, grant, issue, childDoc, 1), refusal)
	if client.writes != 0 || client.snapshot.Plan != &imported || *client.snapshot.Plan.Version != 1 || len(client.snapshot.Plan.Tasks) != 2 {
		t.Fatalf("positional calls changed the imported selection: writes %d, plan %+v", client.writes, client.snapshot.Plan)
	}
	assertNoPositionalRegistration(t, h, facts, issue)
}

func TestRegisterPlanNamesTheIssueBindingOfAPositionalTask(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	h, facts, client := taskRegistrationHarness(t)
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	bound := func(id, reference string) dispatch.DocumentBlock {
		block := taskBlock(id, "implementer")
		block.Attributes["issue"] = reference
		return block
	}
	named := func(id, reference string) PlanReason {
		return PlanReason{Task: id, Reason: "task " + id + " binds workflow " + reference + ", and a task that binds a workflow names one role, not steps: " +
			"give task " + id + " one role in place of its steps, and name its prerequisites in needs."}
	}
	client.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 4, Slug: "plan-md"}
	client.givePlan(planDoc, 1, taskBlock("change", "implementer reviewer"), bound("child", "dispatch://LEGION-209"))
	client.givePlan(planDoc, 2, bound("first", "dispatch://LEGION-209"), bound("second", "dispatch://LEGION-210"))
	const limit, submitted = 20, 22
	many := make([]dispatch.DocumentBlock, 0, submitted)
	firstTwenty := make([]PlanReason, 0, limit)
	for i := range submitted {
		n := submitted - i
		id, reference := fmt.Sprintf("t%02d", n), fmt.Sprintf("dispatch://LEGION-%d", 300+n)
		many = append(many, bound(id, reference))
		if i < limit {
			firstTwenty = append(firstTwenty, named(id, reference))
		}
	}
	client.givePlan(planDoc, 3, many[:limit]...)
	client.givePlan(planDoc, 4, many...)
	withOmissions := append(slices.Clone(firstTwenty), PlanReason{
		Reason: "Legion leaves out 2 more of the tasks that bind another issue's workflow: this answer names the first 20.",
	})

	assertPlanRefused(t, registerPlan(h, grant, issue, planDoc, 1), named("child", "dispatch://LEGION-209"))
	assertPlanRefused(t, registerPlan(h, grant, issue, planDoc, 2),
		named("first", "dispatch://LEGION-209"), named("second", "dispatch://LEGION-210"))
	for _, row := range []struct {
		name    string
		version int
		want    []PlanReason
	}{
		{"twenty-references", 3, firstTwenty},
		{"twenty-two-references", 4, withOmissions},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := registerPlan(h, grant, issue, planDoc, row.version)
			t.Logf("HTTP %d %s", answer.Code, answer.Body)
			assertPlanRefused(t, answer, row.want...)
		})
	}
	if client.writes != 0 || client.snapshot.Plan != nil {
		t.Fatalf("refused positional submissions selected %+v after %d writes", client.snapshot.Plan, client.writes)
	}

	artifact, version := planDoc, 1
	imported := dispatch.WorkflowPlan{
		ID: "14e63de8-c579-4aba-8240-b741bafb856a", Generation: 1, Source: "owner", Group: "owner",
		ArtifactID: &artifact, Version: &version,
		Tasks: []dispatch.WorkflowTask{
			{ID: "change", Role: "implementer", Type: "implementation"},
			{ID: "change-reviewer", Role: "reviewer", Type: "review", Needs: []string{"change"}},
		},
	}
	client.snapshot.Plan = &imported
	if answer := registerPlan(h, grant, issue, planDoc, 1); answer.Code != http.StatusOK || client.writes != 0 {
		t.Fatalf("read of the imported version = %d %s after %d writes, want 200 and no write", answer.Code, answer.Body, client.writes)
	}
	assertNoPositionalRegistration(t, h, facts, issue)
}

func assertNoPositionalRegistration(t *testing.T, h *harness, facts *factRecorder, issue string) {
	t.Helper()
	if got := facts.recorded(); len(got) != 0 {
		t.Errorf("registration produced legacy daemon facts %v", got)
	}
	legacy, err := store.ReadOnly(t.Context(), h.store.Pool(), "read the daemon's positional plan",
		func(ctx context.Context, tx pgx.Tx) (*record.StoredPlan, error) {
			return record.NewStore().Plan(ctx, tx, issue, 1)
		})
	if err != nil || legacy != nil {
		t.Fatalf("positional daemon plan = %+v (%v), want no row", legacy, err)
	}
}

const typedPlanIssue = "LEGION-208"

func authoredPlanBlock(id, role string) dispatch.DocumentBlock {
	block := taskBlock(id, "")
	block.Attributes["role"] = role
	return block
}

type planSelection struct {
	issue, id string
	write     dispatch.TaskPlanWrite
}

type authoredPlanDispatch struct {
	*statusRecorder
	dispatch.TaskPlanClient
	snapshots   map[string]*dispatch.WorkflowPlan
	workflow    dispatch.WorkflowSnapshot
	requests    []planSelection
	snapshotErr error
	selectPlan  func(planSelection, *dispatch.WorkflowPlan) (*dispatch.WorkflowPlan, error)
	replyPlan   func(dispatch.WorkflowPlan) dispatch.WorkflowPlan
}

func (d *authoredPlanDispatch) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return d.TaskPlanClient.WorkflowSnapshot(ctx, issue)
}

func (d *authoredPlanDispatch) PutTaskPlan(ctx context.Context, issue, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return d.TaskPlanClient.PutTaskPlan(ctx, issue, id, write)
}

func (d *authoredPlanDispatch) RoundTrip(r *http.Request) (*http.Response, error) {
	path, ok := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
	issue, operation, found := strings.Cut(path, "/")
	if !ok || !found {
		return nil, fmt.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
	}
	var answer any
	var err error
	switch {
	case r.Method == http.MethodGet && operation == "workflow":
		snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: claim.ProjectOfKey(issue)}
		if d.workflow.Issue == issue {
			snapshot = d.workflow
		}
		snapshot.Plan = d.snapshots[issue]
		answer = snapshot
		err = d.snapshotErr
	case r.Method == http.MethodPut && strings.HasPrefix(operation, "plans/"):
		var write dispatch.TaskPlanWrite
		defer r.Body.Close()
		if err := json.NewDecoder(r.Body).Decode(&write); err != nil {
			return nil, err
		}
		selected, putErr := d.selectTaskPlan(issue, strings.TrimPrefix(operation, "plans/"), write)
		if putErr == nil && d.replyPlan != nil {
			selected = d.replyPlan(selected)
		}
		answer, err = selected, putErr
	default:
		return nil, fmt.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
	}
	response := httptest.NewRecorder()
	response.Header().Set("Content-Type", "application/json")
	if err != nil {
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) {
			return nil, err
		}
		response.WriteHeader(refusal.Status)
		answer = Failure{Code: refusal.Code, Error: refusal.Message}
	}
	if err := json.NewEncoder(response).Encode(answer); err != nil {
		return nil, err
	}
	return response.Result(), nil
}

func (d *authoredPlanDispatch) selectTaskPlan(issue, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	if write.PlanDocument == nil {
		return dispatch.WorkflowPlan{}, errors.New("missing plan document")
	}
	request := planSelection{issue: issue, id: id, write: write}
	d.requests = append(d.requests, request)
	if d.selectPlan != nil {
		if selected, err := d.selectPlan(request, d.snapshots[issue]); selected != nil || err != nil {
			if selected != nil {
				d.snapshots[issue] = selected
				return *selected, err
			}
			return dispatch.WorkflowPlan{}, err
		}
	}
	selected := selectedAuthoredPlan(request)
	d.snapshots[issue] = selected
	return *selected, nil
}

func selectedAuthoredPlan(request planSelection) *dispatch.WorkflowPlan {
	write := request.write
	return &dispatch.WorkflowPlan{
		ID: request.id, Generation: int64(write.Generation), Source: write.Source, Group: write.Group,
		ArtifactID: &write.PlanDocument.ArtifactID, Version: &write.PlanDocument.Version, Tasks: write.Tasks,
	}
}

func (d *authoredPlanDispatch) giveAuthoredPlan(artifact string, version int, blocks ...dispatch.DocumentBlock) {
	for i, block := range blocks {
		if block.Type == plan.TaskBlockType && block.BlockID == "" {
			blocks[i].BlockID = d.documents[artifact] + "/" + d.approvals[artifact].Slug + "#" + block.ID + "@1"
		}
	}
	d.givePlan(artifact, version, blocks...)
}

func authoredPlanHarness(t *testing.T, configure ...func(*Options)) (*harness, *factRecorder, *authoredPlanDispatch) {
	t.Helper()
	d := &authoredPlanDispatch{snapshots: make(map[string]*dispatch.WorkflowPlan)}
	d.TaskPlanClient = dispatch.New("http://dispatch.test", DaemonAPIVersion(), d)
	h, facts, statuses := newArchitectHarnessGating(t, nil, nil, nil, func(options *Options) {
		options.Dispatch = d
		options.Deployment = plan.Deployment{Roles: plan.BuiltinRoles()}
		for _, change := range configure {
			change(options)
		}
	})
	d.statusRecorder = statuses
	seedIssueAt(t, h, typedPlanIssue, phase.Admitted)
	d.documents = map[string]string{planDoc: typedPlanIssue, childDoc: "LEGION-209"}
	d.approvals = map[string]dispatch.Approval{planDoc: {State: "none", LatestVersion: 9, Slug: "plan-md"},
		childDoc: {State: "none", LatestVersion: 3, Slug: "plan-md"}}
	d.plans = make(map[string]dispatch.DocumentVersion)
	return h, facts, d
}

func requireRegisteredPlan(t *testing.T, response *httptest.ResponseRecorder, version int, added ...string) RegisteredPlan {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("register version %d = %d %s, want 200", version, response.Code, response.Body)
	}
	var decoded PlanRegisterResponse
	decodeInto(t, response, &decoded)
	got := decoded.Plan
	if got.Version != version || got.Added == nil || !slices.Equal(*got.Added, added) {
		t.Fatalf("registered version %d with additions %v, want %d with %v", got.Version, got.Added, version, added)
	}
	return got
}

func requireSelectedVersion(t *testing.T, d *authoredPlanDispatch, issue, artifact string, version int) *dispatch.WorkflowPlan {
	t.Helper()
	selected := d.snapshots[issue]
	if selected == nil || selected.ArtifactID == nil || *selected.ArtifactID != artifact || selected.Version == nil || *selected.Version != version {
		t.Fatalf("selected plan of %s = %+v, want %s version %d", issue, selected, artifact, version)
	}
	return selected
}

func assertPlanRefused(t *testing.T, recorder *httptest.ResponseRecorder, reasons ...PlanReason) {
	t.Helper()
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", recorder.Code, recorder.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, recorder, &refusal)
	texts := make([]string, len(reasons))
	for i, reason := range reasons {
		texts[i] = reason.Reason
	}
	want := PlanRefusal{Code: "PLAN_REFUSED", Error: "Legion refused this plan and recorded nothing: " + strings.Join(texts, " "), Reasons: reasons}
	if !reflect.DeepEqual(refusal, want) {
		t.Fatalf("refusal = %+v, want %+v", refusal, want)
	}
}

func givenPlan(issue string, generation uint64, by claim.Token, artifactID string, version int, steps ...plan.Step) intake.PlanGiven {
	return intake.PlanGiven{Issue: issue, Generation: generation, GivenBy: by, Plan: plan.Plan{ArtifactID: artifactID, Version: version,
		Tasks: []plan.Task{{ID: "a", Steps: steps, Text: "Do the change."}}}}
}

var implementerReviewer = []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}

func TestRegisterPlanRefusesToMakeTheTesterAnImplementationRole(t *testing.T) {
	t.Parallel()
	h, facts, d := authoredPlanHarness(t)
	grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	d.giveAuthoredPlan(planDoc, 1, roleBlock("tester", plan.TypeImplementation), authoredPlanBlock("a", "tester"))
	requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 1), 1, "a")
	selected := requireSelectedVersion(t, d, typedPlanIssue, planDoc, 1)
	if len(selected.Tasks) != 1 || selected.Tasks[0].Role != "tester" || selected.Tasks[0].Type != "testing" {
		t.Fatalf("selected tasks = %+v, want the builtin tester with its testing type", selected.Tasks)
	}
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}

func TestRegisterPlanTakesAPlanAndRefusesWithReasons(t *testing.T) {
	t.Parallel()
	h, facts, d := authoredPlanHarness(t)
	architect := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	worker := newLiveClaim(t, h, typedPlanIssue, claim.RoleImplementer).grant(t)
	a := authoredPlanBlock("a", "implementer")
	b := authoredPlanBlock("b", "implementer")
	d.giveAuthoredPlan(planDoc, 1, a, b)
	d.giveAuthoredPlan(planDoc, 2, a, needing(authoredPlanBlock("b", "implementer"), "missing"))
	d.giveAuthoredPlan(planDoc, 3, a, needing(authoredPlanBlock("b", "implementer"), "a"))

	refused(t, registerPlan(h, worker, typedPlanIssue, planDoc, 1), http.StatusForbidden, "ARCHITECT_REQUIRED")
	refusedSaying(t, registerPlan(h, architect, typedPlanIssue, planDoc, 10), http.StatusConflict, "VERSION_NOT_IN_DISPATCH",
		"Dispatch shows "+planDoc+" at version 9, not 10; register a version that Dispatch has")
	assertPlanRefused(t, registerPlan(h, architect, typedPlanIssue, planDoc, 2),
		PlanReason{Task: "b", Reason: "a task names a prerequisite or parent outside its selected plan"})
	if len(d.requests) != 0 || d.snapshots[typedPlanIssue] != nil {
		t.Fatalf("invalid registration reached selection: %+v", d.requests)
	}
	requireRegisteredPlan(t, registerPlan(h, architect, typedPlanIssue, planDoc, 1), 1, "a", "b")
	selected := requireSelectedVersion(t, d, typedPlanIssue, planDoc, 1)
	if len(selected.Tasks) != 2 || selected.Tasks[0].ID != "a" || selected.Tasks[1].ID != "b" || len(selected.Tasks[0].Needs) != 0 || len(selected.Tasks[1].Needs) != 0 {
		t.Fatalf("independent plan = %+v, want two tasks neither of which depends on the other", selected.Tasks)
	}
	requireRegisteredPlan(t, registerPlan(h, architect, typedPlanIssue, planDoc, 1), 1)
	requireRegisteredPlan(t, registerPlan(h, architect, typedPlanIssue, planDoc, 3), 3)
	selected = requireSelectedVersion(t, d, typedPlanIssue, planDoc, 3)
	if len(selected.Tasks) != 2 || !slices.Equal(selected.Tasks[1].Needs, []string{"a"}) {
		t.Fatalf("dependent plan = %+v, want b to need a", selected.Tasks)
	}
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}

func TestRegisterPlanReturnsRetainedAttemptsFromTheSelection(t *testing.T) {
	t.Parallel()
	h, _, d := authoredPlanHarness(t)
	architect := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	build, guide := authoredPlanBlock("build", "implementer"), authoredPlanBlock("guide", "implementer")
	d.giveAuthoredPlan(planDoc, 1, build, guide)
	build.Text = "Build the new widget."
	d.giveAuthoredPlan(planDoc, 2, build, guide)
	requireRegisteredPlan(t, registerPlan(h, architect, typedPlanIssue, planDoc, 1), 1, "build", "guide")

	const buildKey, guideKey = typedPlanIssue + "/plan-md#build@1", typedPlanIssue + "/plan-md#guide@1"
	const building, writing = "d27c9590-ba8d-488f-8297-4655a74712b3", "87f8bb35-cfb8-431b-8995-26b9f7e79b0d"
	d.replyPlan = func(selected dispatch.WorkflowPlan) dispatch.WorkflowPlan {
		selected.Attempts = []dispatch.PlanAttemptSummary{
			{Task: "build", TaskKey: buildKey, Attempt: building, State: "running"},
			{Task: "guide", TaskKey: guideKey, Attempt: writing, State: "waiting"},
		}
		return selected
	}
	got := requireRegisteredPlan(t, registerPlan(h, architect, typedPlanIssue, planDoc, 2), 2)
	want := []RegisteredAttempt{
		{Task: "build", TaskKey: buildKey, Attempt: building, State: "running"},
		{Task: "guide", TaskKey: guideKey, Attempt: writing, State: "waiting"},
	}
	if !slices.Equal(got.Attempts, want) {
		t.Fatalf("registered attempts = %+v, want the committed selection's running and waiting attempts %+v", got.Attempts, want)
	}
}

func roleBlock(name string, typ plan.Type) dispatch.DocumentBlock {
	return dispatch.DocumentBlock{ID: name, Type: plan.RoleBlockType, Attributes: map[string]string{"type": string(typ)}, Text: "# " + name}
}

func TestRegisterPlanJudgesAgainstTheServersDeployment(t *testing.T) {
	t.Parallel()
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	deployment.Roles["checker"] = plan.RoleDef{Name: "checker", Type: plan.TypeTesting, Model: "deployed-model"}
	h := newHarness(t)
	for i, tc := range []struct {
		name                string
		deployment          plan.Deployment
		definition          []dispatch.DocumentBlock
		wantType, wantModel string
	}{
		{"deployed role", deployment, nil, "testing", "deployed-model"},
		{"role authored in the plan", deployment, []dispatch.DocumentBlock{roleBlock("checker", plan.TypeReview)}, "review", ""},
		{"unresolved role", plan.Deployment{}, nil, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := fmt.Sprintf("LEGION-%d", 300+i)
			facts, statuses := planIssue(t, h, issue)
			statuses.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 9, Slug: "plan-md"}
			d := &authoredPlanDispatch{statusRecorder: statuses, snapshots: make(map[string]*dispatch.WorkflowPlan)}
			d.TaskPlanClient = dispatch.New("http://dispatch.test", DaemonAPIVersion(), d)
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
				OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(),
				Record: record.NewStore(), Handlers: []intake.Handler{facts}, Dispatch: d, Deployment: tc.deployment,
			}).Handler
			grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
			d.giveAuthoredPlan(planDoc, 1, append(tc.definition, authoredPlanBlock("a", "checker"))...)
			requireRegisteredPlan(t, registerPlan(h, grant, issue, planDoc, 1), 1, "a")
			selected := requireSelectedVersion(t, d, issue, planDoc, 1)
			if len(selected.Tasks) != 1 || selected.Tasks[0].Role != "checker" || selected.Tasks[0].Type != tc.wantType || selected.Tasks[0].Model != tc.wantModel {
				t.Fatalf("selected tasks = %+v, want checker of type %q and model %q", selected.Tasks, tc.wantType, tc.wantModel)
			}
			assertNoPositionalRegistration(t, h, facts, issue)
		})
	}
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

func TestRegisterPlanTakesARoleARepositorysFileDefines(t *testing.T) {
	t.Parallel()
	reads := 0
	h, facts, d := authoredPlanHarness(t, func(o *Options) {
		o.RepositoryRoles = func(context.Context, string, []string) ([]plan.PlanRole, map[string]plan.Refusal, error) {
			reads++
			return nil, nil, errors.New("repository temporarily unavailable")
		}
	})
	grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	work := authoredPlanBlock("build", "implementer")
	check := authoredPlanBlock("check", "fuzzer")
	check.Attributes["needs"] = "dispatch://" + typedPlanIssue + "/artifact/plan-md#b-build"
	check.Attributes["attests"] = check.Attributes["needs"]
	d.giveAuthoredPlan(planDoc, 1, work, check)
	requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 1), 1, "build", "check")
	selected := requireSelectedVersion(t, d, typedPlanIssue, planDoc, 1)
	if reads != 0 || len(selected.Tasks) != 2 || selected.Tasks[1].Role != "fuzzer" || selected.Tasks[1].Type != "" ||
		!slices.Equal(selected.Tasks[1].Needs, []string{"build"}) || !slices.Equal(selected.Tasks[1].Attests, []string{"build"}) {
		t.Fatalf("selection read role files %d times and stored %+v, want the unresolved fuzzer to check build at launch", reads, selected.Tasks)
	}
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}

func TestARegistrationWhoseReadOfThePlanInForceFailsRecordsNothing(t *testing.T) {
	t.Parallel()
	h, facts, d := authoredPlanHarness(t)
	grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	d.giveAuthoredPlan(planDoc, 1, authoredPlanBlock("a", "implementer"))
	d.snapshotErr = errors.New("the workflow read failed")
	refusedSaying(t, registerPlan(h, grant, typedPlanIssue, planDoc, 1), http.StatusBadGateway, "DISPATCH_FAILED",
		"Dispatch read of "+typedPlanIssue+" failed (GET /api/v2/issues/"+typedPlanIssue+"/workflow: no further detail is available); retry plan registration")
	if len(d.requests) != 0 || d.snapshots[typedPlanIssue] != nil {
		t.Fatalf("a failed workflow read reached selection: %+v", d.requests)
	}
	d.snapshotErr = nil
	requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 1), 1, "a")
	if len(d.requests) != 1 {
		t.Fatalf("got %d selection requests, want one after recovery", len(d.requests))
	}
	requireSelectedVersion(t, d, typedPlanIssue, planDoc, 1)
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}

func TestARegistrationWhoseReadOfTheRecordFailsIsAnsweredRecordUnavailable(t *testing.T) {
	t.Parallel()
	h, facts, d := authoredPlanHarness(t)
	grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	d.giveAuthoredPlan(planDoc, 1, authoredPlanBlock("a", "implementer"))
	d.selectPlan = func(request planSelection, held *dispatch.WorkflowPlan) (*dispatch.WorkflowPlan, error) {
		if held == nil {
			return selectedAuthoredPlan(request), errors.New("lost the selection reply after commit")
		}
		return held, nil
	}
	refusedSaying(t, registerPlan(h, grant, typedPlanIssue, planDoc, 1), http.StatusBadGateway, "DISPATCH_UNAVAILABLE",
		"Dispatch did not confirm the task plan selection")
	selected := requireSelectedVersion(t, d, typedPlanIssue, planDoc, 1)
	requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 1), 1)
	if len(d.requests) != 2 || !reflect.DeepEqual(d.requests[0], d.requests[1]) || d.snapshots[typedPlanIssue] != selected {
		t.Fatalf("retry changed the selected plan or request: %+v", d.requests)
	}
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}

func TestRegisterPlanWritesEveryTasksStepsAsAList(t *testing.T) {
	t.Parallel()
	answer := PlanRegisterResponse{Plan: registeredPlan(plan.Plan{ArtifactID: planDoc, Version: 7,
		Tasks: []plan.Task{{ID: "a"}, {ID: "b", Steps: []plan.Step{{Role: "implementer"}}}}}, nil, nil)}
	for _, tc := range []struct {
		contract int
		want     string
	}{
		{OwnerPlanContract, `{"plan":{"version":7,"tasks":[{"id":"a","steps":[]},{"id":"b","steps":["implementer"]}]}}`},
		{entryNumber(severalTasksContract), `{"plan":{"version":7,"added":[],"tasks":[{"id":"a","steps":[],"needs":[]},{"id":"b","steps":["implementer"],"needs":[]}]}}`},
	} {
		shaped, _ := shapeAnswer(AnswerPlanRegister, answer, tc.contract, tc.contract)
		encoded, err := json.Marshal(shaped)
		if err != nil {
			t.Fatalf("marshal the answer: %v", err)
		}
		if string(encoded) != tc.want {
			t.Errorf("register_plan answers contract %d %s, want %s: every task carries `steps`, and from the several-tasks entry `needs` and the plan `added`, each a list and never null",
				tc.contract, encoded, tc.want)
		}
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

func TestRegisterPlanNamesTheActEachRunningTaskStandsAt(t *testing.T) {
	t.Parallel()
	running := []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, Role: claim.RoleReviewer}}
	answer := PlanRegisterResponse{Plan: registeredPlan(plan.Plan{ArtifactID: planDoc, Version: 3, Tasks: []plan.Task{
		{ID: "a", Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}}, {ID: "b"}}}, running, nil)}
	shaped, _ := shapeAnswer(AnswerPlanRegister, answer, entryNumber(runningStepContract), entryNumber(runningStepContract))
	encoded, err := json.Marshal(shaped)
	if err != nil {
		t.Fatalf("marshal the answer: %v", err)
	}
	const want = `{"plan":{"version":3,"tasks":[{"id":"a","steps":["implementer","reviewer"],"running":[` +
		`{"kind":"step","place":2,"role":"reviewer"}]},{"id":"b","steps":[]}]}}`
	if string(encoded) != want {
		t.Errorf("register_plan answers %s,\nwant %s: the act task a stands at, and no `running` on task b", encoded, want)
	}
}

func servedVersion(t *testing.T, name string, status int, artifactID string) (dispatch.DocumentVersion, error) {
	t.Helper()
	body := dispatchtest.VersionBlocksFixture(t, name)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/artifacts/" + artifactID + "/versions/1":
			w.WriteHeader(status)
			_, _ = w.Write(body)
		case "/api/v2/artifacts/" + artifactID:
			_, _ = w.Write([]byte(`{"id":"` + artifactID + `","issue_key":"ACME-1","slug":"plan-md"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	return dispatch.New(server.URL, DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", nil)).PlanDocument(t.Context(), artifactID, 1)
}

func TestRegisterPlanAnswersADocumentItCannotRead(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	h, facts, statuses := authoredPlanHarness(t, func(opts *Options) {
		opts.Log = slog.New(slog.NewJSONHandler(&logs, redact.HandlerOptions(nil)))
	})
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	bad := authoredPlanBlock("a", "implementer")
	bad.Attributes["steps"] = "reviewer"
	statuses.giveAuthoredPlan(planDoc, 1, bad)
	statuses.givePlan(planDoc, 2, dispatch.DocumentBlock{ID: "note", Type: "callout", Attributes: map[string]string{}, Text: "No task here."})

	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1),
		PlanReason{Reason: "task a needs one role without steps or an owner attribute."})
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 2),
		PlanReason{Reason: "Give each runnable task one role and name its prerequisites in needs."})
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-208", childDoc, 1), http.StatusNotFound, "ARTIFACT_NOT_ON_ISSUE",
		childDoc+" is not a document of LEGION-208")
	statuses.planErr = dispatch.ErrNoBlocks
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1), http.StatusBadGateway, "PLAN_UNREADABLE",
		"Dispatch gave version 1 of "+planDoc+" without its blocks, so Legion cannot read a plan from it: that Dispatch predates the plan's blocks. "+
			"Nothing was recorded; give the plan again once Dispatch is upgraded")
	const privateCode = "SYNTHETIC_TEST_CREDENTIAL_UPSTREAM_CODE"
	const privateBody = "SYNTHETIC-TEST-CREDENTIAL-UPSTREAM-BODY"
	assertReadFailure := func(causes ...string) {
		t.Helper()
		before := logs.Len()
		refusal := refused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1), http.StatusBadGateway, "DISPATCH_FAILED")
		for _, part := range append([]string{planDoc + " at version 1", "retry", "plan registration"}, causes...) {
			if !strings.Contains(refusal, part) {
				t.Errorf("the refusal %q does not name %q", refusal, part)
			}
		}
		logged := logs.String()[before:]
		if got := strings.Count(logged, `"level":"WARN"`); got != 1 {
			t.Errorf("the failed read wrote %d warnings, want one", got)
		}
		for _, part := range append([]string{`"artifact":"` + planDoc + `"`, `"version":1`}, causes...) {
			if !strings.Contains(logged, part) {
				t.Errorf("the log %q does not name %q", logged, part)
			}
		}
		for _, private := range []string{"fixture-password", privateCode, privateBody} {
			if strings.Contains(refusal, private) || strings.Contains(logged, private) {
				t.Error("the Dispatch read failure exposed a synthetic credential")
			}
		}
	}
	statuses.planErr = &dispatch.TransientError{Err: syscall.ECONNRESET}
	assertReadFailure("connection reset")
	statuses.planErr = fmt.Errorf("GET https://fixture-user:fixture-password@example.test/version: %w", context.DeadlineExceeded)
	assertReadFailure("context deadline exceeded")
	statuses.planErr = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: privateCode, Message: privateBody}
	assertReadFailure("503")
	if _, statuses.planErr = servedVersion(t, "older-build-newer-content.json", http.StatusConflict, planDoc); statuses.planErr == nil {
		t.Fatal("the real client read the older build's refusal as a version")
	}
	assertReadFailure("409", "DOC_NEWER_CONTENT")
	if len(statuses.requests) != 0 {
		t.Fatalf("unreadable documents reached selection: %+v", statuses.requests)
	}
	statuses.planErr = nil
	statuses.giveAuthoredPlan(planDoc, 1, authoredPlanBlock("a", "implementer"))
	retried := requireRegisteredPlan(t, registerPlan(h, architect.grant(t), typedPlanIssue, planDoc, 1), 1, "a")
	if len(retried.Tasks) != 1 || retried.Tasks[0].ID != "a" || len(statuses.requests) != 1 {
		t.Fatalf("registration after Dispatch recovered answered %+v and selected %+v, want one selection of task a", retried, statuses.requests)
	}
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}

func TestRegisterPlanRefusesAVersionDispatchServesAsAStoredFile(t *testing.T) {
	t.Parallel()
	h, facts, statuses := planHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	dispatchServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/artifacts/"+planDoc+"/versions/1" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="plan-v1.md"; filename*=UTF-8''plan-v1.md`)
		_, _ = w.Write([]byte(`{"markdown":"","number":1,"version":{"number":1},"blocks":[]}`))
	}))
	defer dispatchServer.Close()
	read, err := dispatch.New(dispatchServer.URL, DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", dispatchServer.Client().Transport)).PlanDocument(t.Context(), planDoc, 1)
	if !errors.Is(err, dispatch.ErrStoredFile) {
		t.Fatalf("the real client read the stored file as %+v, %v; want dispatch.ErrStoredFile", read, err)
	}
	statuses.planErr = err
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1), http.StatusConflict, "PLAN_VERSION_STORED_FILE",
		"Dispatch serves version 1 of "+planDoc+" as a stored file's bytes, not as Markdown, so Legion cannot read a plan from it. "+
			"Nothing was recorded; register a version of the plan that is written as Markdown")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the stored file recorded %#v, want nothing", got)
	}
}

func TestRegisterPlanReadsEachParentInTheRegisteredDocument(t *testing.T) {
	t.Parallel()
	h, facts, d := authoredPlanHarness(t)
	grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	parented := func(block dispatch.DocumentBlock, parent string) dispatch.DocumentBlock {
		block.Attributes["parent"] = parent
		return block
	}
	const local, other = "dispatch://LEGION-208/artifact/plan-md#b-a", "dispatch://LEGION-208/spec#b-a"
	a := authoredPlanBlock("a", "implementer")
	d.giveAuthoredPlan(planDoc, 1, a, parented(taskBlock("e1", ""), local))
	d.giveAuthoredPlan(planDoc, 2, a, parented(authoredPlanBlock("e1", "implementer"), local))
	d.giveAuthoredPlan(planDoc, 3, a, parented(authoredPlanBlock("b", "implementer"), other))
	d.giveAuthoredPlan(planDoc, 4, a, parented(authoredPlanBlock("b", "implementer"), "dispatch://LEGION-208/artifact/plan-md#b-gone"))
	d.giveAuthoredPlan(planDoc, 5, a, parented(authoredPlanBlock("b", "implementer"), local+" "+local))
	d.giveAuthoredPlan(planDoc, 6, parented(authoredPlanBlock("a", "implementer"), "dispatch://LEGION-208/artifact/plan-md#b-b"),
		parented(authoredPlanBlock("b", "implementer"), local))
	got := requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 1), 1, "a")
	if len(got.Tasks) != 1 || got.Tasks[0].ID != "a" {
		t.Fatalf("registered %+v, want only runnable task a", got)
	}
	assertPlanRefused(t, registerPlan(h, grant, typedPlanIssue, planDoc, 2), PlanReason{Reason: "detail block e1 cannot declare a runnable role."})
	got = requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 3), 3, "b")
	if len(got.Tasks) != 2 || got.Tasks[0].ID != "a" || got.Tasks[1].ID != "b" {
		t.Fatalf("registered %+v, want both a and b when the parent is in another document", got)
	}
	assertPlanRefused(t, registerPlan(h, grant, typedPlanIssue, planDoc, 4),
		PlanReason{Task: "b", Reason: "a task names a prerequisite or parent outside its selected plan"})
	assertPlanRefused(t, registerPlan(h, grant, typedPlanIssue, planDoc, 5),
		PlanReason{Reason: `task block b: its parent "` + local + ` ` + local + `" is not one dispatch:// reference.`})
	assertPlanRefused(t, registerPlan(h, grant, typedPlanIssue, planDoc, 6),
		PlanReason{Reason: "task blocks a, b stand under each other, so none of them has a place in the plan."})
	if len(d.requests) != 2 {
		t.Fatalf("got %d selection requests, want only versions 1 and 3", len(d.requests))
	}
	requireSelectedVersion(t, d, typedPlanIssue, planDoc, 3)
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}

func TestAVersionWithElementsAnswersItsOneTask(t *testing.T) {
	t.Parallel()
	const issue, artifact = "ACME-1", "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d02"
	document, err := servedVersion(t, "plan-with-parent.json", http.StatusOK, artifact)
	if err != nil {
		t.Fatalf("read the older document: %v", err)
	}
	blocks := make([]plan.Block, len(document.Blocks))
	for i, block := range document.Blocks {
		blocks[i] = plan.Block(block)
	}
	given, err := plan.FromBlocks(artifact, dispatch.DocumentRef(issue, false, "plan-md"), 1, blocks)
	want := []plan.Element{{ID: "t1", Of: "default", Under: "default"}, {ID: "t2", Of: "default", Under: "default"}, {ID: "t3", Of: "default", Under: "default"}}
	if err != nil || len(given.Tasks) != 1 || given.Tasks[0].ID != "default" || given.Tasks[0].Text != "Ship the parser." || !reflect.DeepEqual(given.Elements, want) {
		t.Fatalf("older plan = %+v, %v, want one task default with its own text and elements %+v", given, err, want)
	}
	h, facts, d := authoredPlanHarness(t)
	seedIssueAt(t, h, issue, phase.Admitted)
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	d.documents[artifact] = issue
	d.approvals[artifact] = dispatch.Approval{State: "none", LatestVersion: 2, Slug: "plan-md"}
	d.plans[planVersion(artifact, 1)] = document
	imported := &dispatch.WorkflowPlan{ID: "14e63de8-c579-4aba-8240-b741bafb856a", Generation: 1, Source: "owner", Group: "owner",
		ArtifactID: new(artifact), Version: new(1), Tasks: []dispatch.WorkflowTask{{ID: "default", Role: "implementer", Type: "implementation"}}}
	d.snapshots[issue] = imported
	got := requireRegisteredPlan(t, registerPlan(h, grant, issue, artifact, 1), 1)
	if len(got.Tasks) != 1 || got.Tasks[0].ID != "default" || got.Tasks[0].Steps == nil || len(got.Tasks[0].Steps) != 0 {
		t.Fatalf("imported plan with details = %+v, want only task default", got)
	}
	d.givePlan(artifact, 2, document.Blocks...)
	assertPlanRefused(t, registerPlan(h, grant, issue, artifact, 2),
		PlanReason{Reason: "Give each runnable task one role and name its prerequisites in needs."})
	if len(d.requests) != 0 || d.snapshots[issue] != imported {
		t.Fatalf("the older document changed its selected plan: %+v", d.snapshots[issue])
	}
	assertNoPositionalRegistration(t, h, facts, issue)
}

type importedPlanReadClient struct {
	*dispatch.HTTPClient
	snapshot dispatch.WorkflowSnapshot
}

func importedHTTPPlan(client *dispatch.HTTPClient, issue, artifact string) *importedPlanReadClient {
	return &importedPlanReadClient{HTTPClient: client, snapshot: dispatch.WorkflowSnapshot{
		Issue: issue, Project: claim.ProjectOfKey(issue), Plan: &dispatch.WorkflowPlan{
			ID: "14e63de8-c579-4aba-8240-b741bafb856a", Generation: 1, Source: "owner", Group: "owner",
			ArtifactID: new(artifact), Version: new(1), Tasks: []dispatch.WorkflowTask{{ID: "default", Role: "implementer", Type: "implementation"}},
		},
	}}
}

func (d *importedPlanReadClient) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != d.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("unexpected workflow read of %s", issue)
	}
	return d.snapshot, nil
}

func TestRegisterPlanReadsItsDispatchDocument(t *testing.T) {
	t.Parallel()
	checkRegisterPlanDispatchReads(t)
	checkRegisterPlanOwnershipReads(t)
}

func checkRegisterPlanOwnershipReads(t *testing.T) {
	t.Helper()
	const (
		issue        = "LEGION-209"
		issueRead    = "GET /api/v2/issues/LEGION-209?exclude=artifacts"
		approvalRead = "GET /api/v2/artifacts/" + planDoc
		versionRead  = approvalRead + "/versions/1?include=blocks&task-identities=true"
		listRead     = "GET /api/v2/issues?continuation=true&limit=250&project=LEGION"
		marker       = "SYNTHETIC-TEST-CREDENTIAL-ownership-response"
	)
	const versionBody = `{"number":1,"markdown":":::plan_task{#default}\nShip the parser.\n:::","blocks":[{"id":"default","type":"plan_task","from":0,"to":43}]}`
	for _, row := range []struct {
		name        string
		listStatus  int
		issueInList bool
	}{
		{name: "issue read fails and project list omits the issue", listStatus: http.StatusOK},
		{name: "issue read and project list both fail", listStatus: http.StatusBadGateway},
		{name: "the project listing supplies the issue and the plan registers", listStatus: http.StatusOK, issueInList: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []string
			httpServer := registrationDispatchServer(t, func(w http.ResponseWriter, r *http.Request) {
				request := r.Method + " " + r.URL.RequestURI()
				mu.Lock()
				requests = append(requests, request)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch request {
				case issueRead:
					w.WriteHeader(http.StatusServiceUnavailable)
				case listRead:
					if row.listStatus == http.StatusOK {
						if row.issueInList {
							_, _ = w.Write(dispatchtest.RawPage([]byte(`[{"key":"LEGION-209","parent":"LEGION-208","status":"todo"}]`)))
							return
						}
						_, _ = w.Write(dispatchtest.RawPage([]byte(`[{"key":"LEGION-208","status":"in_progress"}]`)))
						return
					}
					w.WriteHeader(row.listStatus)
				case approvalRead:
					_, _ = w.Write([]byte(`{"issue_key":"LEGION-209","slug":"plan-md","approval":{"state":"draft","latest_version":1}}`))
					return
				case versionRead:
					_, _ = w.Write([]byte(versionBody))
					return
				default:
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write([]byte(`{"error":"upstream fixture included a credential ` + marker + `"}`))
			})
			var logged lockedLog
			log := slog.New(slog.NewTextHandler(&logged, nil))
			client := dispatch.New(httpServer.URL, DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", httpServer.Client().Transport))
			h, facts, _ := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
				opts.Dispatch, opts.Log = importedHTTPPlan(client, issue, planDoc), log
			})
			seedTree(t, h, "LEGION-208")
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			if kept := readIssue(t, h, issue); kept != nil {
				t.Fatalf("the ownership fallback needs an unrecorded issue, found %s", issue)
			}
			answer := registerPlan(h, architect.grant(t), issue, planDoc, 1)

			assertDispatchValueOmitted(t, answer, &logged, marker)
			mu.Lock()
			gotRequests := slices.Clone(requests)
			mu.Unlock()
			wantRequests := []string{issueRead, listRead}
			if row.issueInList {
				wantRequests = append(wantRequests, approvalRead, versionRead, approvalRead)
			}
			if !slices.Equal(gotRequests, wantRequests) {
				t.Errorf("Dispatch requests = %q, want %q", gotRequests, wantRequests)
			}
			issueCause := regexp.QuoteMeta(issueRead) + `[^0-9]*\b503\b`
			if row.issueInList {
				if answer.Code != http.StatusOK {
					t.Errorf("registration = %d %s, want HTTP 200 after the ownership fallback", answer.Code, answer.Body)
				}
				requireRegisteredPlan(t, answer, 1)
				assertNoPositionalRegistration(t, h, facts, issue)
				warnings := logged.lines("level=WARN")
				if len(warnings) != 1 || !strings.Contains(warnings[0], "plan registration") || !regexp.MustCompile(issueCause).MatchString(warnings[0]) {
					t.Errorf("warnings = %q, want one with the failed ownership GET and its 503 status", warnings)
				}
				return
			}
			want := []string{`\bplan registration\b`, issueCause}
			if row.listStatus != http.StatusOK {
				want = append(want, regexp.QuoteMeta(listRead)+`[^0-9]*\b502\b`)
			}
			assertRegistrationReadFailure(t, answer, &logged, want...)
			assertNoPositionalRegistration(t, h, facts, issue)
		})
	}
}

func registrationDispatchServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	_ = server.Listener.Close()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server
}

func assertRegistrationReadFailure(t *testing.T, answer *httptest.ResponseRecorder, logged *lockedLog, want ...string) {
	t.Helper()
	refusal := refused(t, answer, http.StatusBadGateway, "DISPATCH_FAILED")
	check := func(surface, text string) {
		t.Helper()
		for _, pattern := range want {
			if !regexp.MustCompile(pattern).MatchString(text) {
				t.Errorf("%s lacks %s: %q", surface, pattern, text)
			}
		}
	}
	check("response", refusal)
	if warnings := logged.lines("level=WARN"); len(warnings) != 1 {
		t.Errorf("Dispatch failure warnings = %d, want one", len(warnings))
	} else {
		check("warning", warnings[0])
	}
}

func assertDispatchValueOmitted(t *testing.T, answer *httptest.ResponseRecorder, logged *lockedLog, marker string) {
	t.Helper()
	if strings.Contains(answer.Body.String(), marker) || strings.Contains(fmt.Sprint(answer.Header()), marker) {
		t.Error("the response exposed the synthetic credential")
	}
	if strings.Contains(logged.String(), marker) {
		t.Error("the log exposed the synthetic credential")
	}
}

func checkRegisterPlanDispatchReads(t *testing.T) {
	t.Helper()
	const (
		issue         = "ACME-1"
		artifact      = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d02"
		artifactPath  = "/api/v2/artifacts/" + artifact
		versionPath   = artifactPath + "/versions/1"
		versionTarget = versionPath + "?include=blocks&task-identities=true"
		approval      = `{"id":"` + artifact + `","issue_key":"ACME-1","slug":"plan-md","approval":{"state":"none","latest_version":1}}`
		fakeSecret    = "SYNTHETIC-TEST-CREDENTIAL-plan-response"
		requestBudget = 10 * time.Second
	)
	versionBody := dispatchtest.VersionBlocksFixture(t, "plan-with-parent.json")
	for _, tc := range []struct {
		name       string
		failedRead int
		path       string
		status     int
		cause      string
		attachment bool
		truncated  bool
	}{
		{name: "registers a version with elements", failedRead: -1},
		{name: "version read reaches its deadline", failedRead: 1, path: versionPath, cause: `\bdeadline (exceeded|expired)\b`},
		{name: "approval read returns a stored file", failedRead: 0, path: artifactPath, status: http.StatusOK, cause: `(?i)\bstored[ -]file\b`, attachment: true},
		{name: "approval read returns 504 with a truncated body", failedRead: 0, path: artifactPath, status: http.StatusGatewayTimeout, cause: `\b504\b`, truncated: true},
		{name: "version read returns 503", failedRead: 1, path: versionPath, status: http.StatusServiceUnavailable, cause: `\b503\b`},
		{name: "artifact metadata read returns 500", failedRead: 2, path: artifactPath, status: http.StatusInternalServerError, cause: `\b500\b`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantRequests := []string{"GET " + artifactPath, "GET " + versionTarget, "GET " + artifactPath}
			if tc.failedRead >= 0 {
				wantRequests = wantRequests[:tc.failedRead+1]
			}
			deadline := tc.failedRead >= 0 && tc.status == 0
			start := time.Now()
			requestClock := clocktest.New(start)
			canceled := make(chan error, 1)
			wait := testwait.Context(t)
			var mu sync.Mutex
			var requests []string
			dispatchServer := registrationDispatchServer(t, func(w http.ResponseWriter, r *http.Request) {
				target := r.URL.Path
				if query := r.URL.Query().Encode(); query != "" {
					target += "?" + query
				}
				request := r.Method + " " + target
				mu.Lock()
				index := len(requests)
				requests = append(requests, request)
				mu.Unlock()
				if index >= len(wantRequests) || request != wantRequests[index] {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case index == tc.failedRead && deadline:
					if armed := requestClock.Armed(); len(armed) != 1 || !armed[0].Equal(start.Add(requestBudget)) {
						t.Errorf("Dispatch version request armed %v, want a single deadline ten seconds after %s", armed, start)
						canceled <- nil
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					requestClock.Advance(requestBudget)
					select {
					case <-r.Context().Done():
					case <-wait.Done():
					}
					canceled <- r.Context().Err()
				case index == tc.failedRead:
					body := `{"error":"backend authentication failed with token ` + fakeSecret + `"}`
					if tc.attachment {
						w.Header().Set("Content-Disposition", `attachment; filename="synthetic-fixture.md"`)
						body = approval
					}
					if tc.truncated {
						w.Header().Set("Content-Length", fmt.Sprint(len(body)))
						body = strings.TrimSuffix(body, `"}`)
					}
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(body))
				case target == versionTarget:
					_, _ = w.Write(versionBody)
				default:
					_, _ = w.Write([]byte(approval))
				}
			})
			var logged lockedLog
			logger := slog.New(slog.NewTextHandler(&logged, nil))
			client := dispatch.New(dispatchServer.URL, DaemonAPIVersion(),
				dispatch.BearerTransport("dispatch-test-token", dispatchServer.Client().Transport),
				dispatch.WithRequestClock(func(method, path string) clock.Clock {
					if deadline && method == http.MethodGet && strings.HasPrefix(path, versionPath+"?") {
						return requestClock
					}
					return nil
				}))
			h, _, facts := newWorkflowHarnessWith(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()}, func(opts *Options) {
				opts.Dispatch = importedHTTPPlan(client, issue, artifact)
				opts.Log = logger
			})
			seedIssueAt(t, h, issue, phase.Admitted)
			architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
			answer := registerPlan(h, architect.grant(t), issue, artifact, 1)

			mu.Lock()
			gotRequests := slices.Clone(requests)
			mu.Unlock()
			if !slices.Equal(gotRequests, wantRequests) {
				t.Fatalf("Dispatch requests = %q, want %q", gotRequests, wantRequests)
			}
			if deadline {
				if err := testwait.Receive(t, "the Dispatch version request to disconnect", canceled); !errors.Is(err, context.Canceled) {
					t.Errorf("the Dispatch stub observed %v, want the version request canceled", err)
				}
			}
			assertNoPositionalRegistration(t, h, facts, issue)
			if tc.failedRead < 0 {
				got := requireRegisteredPlan(t, answer, 1)
				if len(got.Tasks) != 1 || got.Tasks[0].ID != "default" || got.Tasks[0].Steps == nil || len(got.Tasks[0].Steps) != 0 {
					t.Fatalf("imported plan with details = %+v, want only task default", got)
				}
				return
			}

			assertDispatchValueOmitted(t, answer, &logged, fakeSecret)
			message := refused(t, answer, http.StatusBadGateway, "DISPATCH_FAILED")
			path := `(^|[[:space:]"'=])` + regexp.QuoteMeta(tc.path) + `([?[:space:]"',:]|$)`
			type diagnosticFact struct{ name, pattern string }
			diagnostic := []diagnosticFact{
				{"artifact", regexp.QuoteMeta(artifact)},
				{"version 1", `\b(version["=: ]+|versions/)1\b`},
				{"HTTP method", `\bGET\b`},
				{"Dispatch request path", path},
				{"upstream cause", tc.cause},
			}
			if tc.path == versionPath {
				diagnostic = append(diagnostic,
					diagnosticFact{"block query", `[?&]include=blocks\b`},
					diagnosticFact{"task identity query", `[?&]task-identities=true\b`})
			}
			if deadline {
				diagnostic = append(diagnostic, diagnosticFact{"ten-second request budget", `\b10[[:space:]]*s(ec(ond)?s?)?\b`})
			}
			if tc.truncated {
				diagnostic = append(diagnostic,
					diagnosticFact{"incomplete response body", `(?i)\b(EOF|truncat\w*|incomplete|closed\b.+\b(response|body))\b`})
			}
			assertDiagnostic := func(surface, text string) {
				t.Helper()
				for _, fact := range diagnostic {
					if !regexp.MustCompile(fact.pattern).MatchString(text) {
						t.Errorf("%s omits %s (%s): %q", surface, fact.name, fact.pattern, text)
					}
				}
			}
			assertDiagnostic("response", message)
			if lines := logged.lines("level=WARN"); len(lines) != 1 {
				t.Errorf("got %d Dispatch failure warnings for %s, want one", len(lines), artifact)
			} else {
				assertDiagnostic("log record", lines[0])
			}
		})
	}
}

func needing(block dispatch.DocumentBlock, needs string) dispatch.DocumentBlock {
	block.Attributes["needs"] = needs
	return block
}

func childRef(id string) string { return "dispatch://LEGION-209/artifact/plan-md#b-" + id }

func (w planWorld) givesWithSlug() {
	w.h.handoffs.approvals[childDoc] = dispatch.Approval{State: "none", LatestVersion: 3, Slug: "plan-md"}
}

func TestARegisteredPlanStoresItsNeedsAsTaskIds(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	h, facts, d := authoredPlanHarness(t)
	seedMember(t, h, child, typedPlanIssue)
	grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	work := func(id string) dispatch.DocumentBlock { return authoredPlanBlock(id, "implementer") }
	d.giveAuthoredPlan(childDoc, 1, work("a"), work("b"), needing(work("c"), childRef("b")),
		needing(work("d"), childRef("a")+" "+childRef("c")), needing(work("e"), childRef("d")))
	got := requireRegisteredPlan(t, registerPlan(h, grant, child, childDoc, 1), 1, "a", "b", "c", "d", "e")
	selected := requireSelectedVersion(t, d, child, childDoc, 1)
	if len(got.Tasks) != 5 || len(selected.Tasks) != 5 {
		t.Fatalf("child plan versions hold %+v and %+v, want five tasks", got.Tasks, selected.Tasks)
	}
	for i, want := range [][]string{{}, {}, {"b"}, {"a", "c"}, {"d"}} {
		registered, stored := got.Tasks[i], selected.Tasks[i]
		id := string(rune('a' + i))
		if registered.ID != id || stored.ID != id || stored.BlockID != child+"/plan-md#"+id+"@1" ||
			registered.Needs == nil || !slices.Equal(*registered.Needs, want) || !slices.Equal(stored.Needs, want) {
			t.Errorf("task %s: answer %+v, selected %+v, want stable block and needs %v", id, registered, stored, want)
		}
	}
	assertNoPositionalRegistration(t, h, facts, child)
}

func TestRegisterPlanRequiresPreparationBeforeADependentReviewer(t *testing.T) {
	t.Parallel()
	h, facts, d := authoredPlanHarness(t)
	grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	build := authoredPlanBlock("build", "implementer")
	require := func(needs string) dispatch.DocumentBlock {
		review := needing(authoredPlanBlock("inspect", "reviewer"), needs)
		review.Attributes["attests"] = "build"
		return review
	}
	d.giveAuthoredPlan(planDoc, 1, build)
	requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 1), 1, "build")
	d.giveAuthoredPlan(planDoc, 2, build, require("missing"))
	assertPlanRefused(t, registerPlan(h, grant, typedPlanIssue, planDoc, 2),
		PlanReason{Task: "inspect", Reason: "a task names a prerequisite or parent outside its selected plan"})
	requireSelectedVersion(t, d, typedPlanIssue, planDoc, 1)
	d.giveAuthoredPlan(planDoc, 3, build, require("build"))
	requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 3), 3, "inspect")
	selected := requireSelectedVersion(t, d, typedPlanIssue, planDoc, 3)
	if len(selected.Tasks) != 2 || selected.Tasks[1].Role != "reviewer" || !slices.Equal(selected.Tasks[1].Needs, []string{"build"}) ||
		!slices.Equal(selected.Tasks[1].Attests, []string{"build"}) || len(d.requests) != 2 {
		t.Fatalf("selected %+v, want the review to depend on and attest the separate build", selected.Tasks)
	}
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}

func TestRegisterPlanNamesTheTasksItsVersionAdds(t *testing.T) {
	t.Parallel()
	h, facts, d := authoredPlanHarness(t)
	grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	a, b := authoredPlanBlock("a", "implementer"), needing(authoredPlanBlock("b", "reviewer"), "a")
	c := needing(authoredPlanBlock("c", "implementer"), "b")
	d.giveAuthoredPlan(planDoc, 1, a, b)
	d.giveAuthoredPlan(planDoc, 2, a, b, c)
	d.giveAuthoredPlan(planDoc, 3, a, needing(authoredPlanBlock("b", "tester"), "a"), c)
	for _, tc := range []struct {
		version int
		added   []string
	}{
		{1, []string{"a", "b"}}, {1, nil}, {2, []string{"c"}}, {3, nil},
	} {
		requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, tc.version), tc.version, tc.added...)
	}
	selected := requireSelectedVersion(t, d, typedPlanIssue, planDoc, 3)
	if len(selected.Tasks) != 3 || selected.Tasks[1].Role != "tester" || selected.Tasks[1].BlockID != "LEGION-208/plan-md#b@1" {
		t.Fatalf("selected %+v, want b's updated role and unchanged block identity", selected.Tasks)
	}
	d.selectPlan = func(_ planSelection, held *dispatch.WorkflowPlan) (*dispatch.WorkflowPlan, error) { return held, nil }
	for _, version := range []int{2, 1} {
		assertPlanRefused(t, registerPlan(h, grant, typedPlanIssue, planDoc, version),
			PlanReason{Reason: "Dispatch selected another document version."})
		if d.snapshots[typedPlanIssue] != selected {
			t.Fatal("a refused older version replaced the selection")
		}
	}
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}

func TestRegisterPlanCanAddAndRetextAnImplementerWithoutAReader(t *testing.T) {
	t.Parallel()
	h, facts, d := authoredPlanHarness(t)
	grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	a := authoredPlanBlock("a", "implementer")
	x := needing(authoredPlanBlock("x", "implementer"), "a")
	d.giveAuthoredPlan(planDoc, 1, a)
	d.giveAuthoredPlan(planDoc, 2, a, x)
	x.Text = "Do the follow-up change."
	d.giveAuthoredPlan(planDoc, 3, a, x)
	requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 1), 1, "a")
	requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 2), 2, "x")
	requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 3), 3)
	selected := requireSelectedVersion(t, d, typedPlanIssue, planDoc, 3)
	if len(selected.Tasks) != 2 || selected.Tasks[1].ID != "x" || selected.Tasks[1].Role != "implementer" ||
		len(selected.Tasks[1].Attests) != 0 || !slices.Equal(selected.Tasks[1].Needs, []string{"a"}) ||
		!reflect.DeepEqual(d.requests[1].write.Tasks, d.requests[2].write.Tasks) {
		t.Fatalf("selected %+v, want the same unattested graph after a document text edit", selected.Tasks)
	}
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}
func TestRegisterPlanRefusesACycleOfNeedsNamingIt(t *testing.T) {
	t.Parallel()
	h, facts, d := authoredPlanHarness(t)
	grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	a, b := authoredPlanBlock("a", "implementer"), authoredPlanBlock("b", "implementer")
	d.giveAuthoredPlan(planDoc, 1, a, b)
	requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 1), 1, "a", "b")
	held := requireSelectedVersion(t, d, typedPlanIssue, planDoc, 1)
	d.giveAuthoredPlan(planDoc, 2, needing(a, "b"), needing(b, "a"))
	const cycle = "task a is in a cycle of dependencies"
	d.selectPlan = func(request planSelection, _ *dispatch.WorkflowPlan) (*dispatch.WorkflowPlan, error) {
		tasks := request.write.Tasks
		if len(tasks) != 2 || tasks[0].ID != "a" || tasks[1].ID != "b" ||
			!slices.Equal(tasks[0].Needs, []string{"b"}) || !slices.Equal(tasks[1].Needs, []string{"a"}) {
			t.Fatalf("Dispatch received %+v, want the two cyclic edges", tasks)
		}
		return nil, &dispatch.Error{Status: http.StatusBadRequest, Message: cycle}
	}
	assertPlanRefused(t, registerPlan(h, grant, typedPlanIssue, planDoc, 2), PlanReason{Reason: cycle})
	if d.snapshots[typedPlanIssue] != held {
		t.Fatal("the refused cycle changed the selected plan")
	}
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}

func TestRegisterPlanAnswersAPlanOfManyCausesWithinABound(t *testing.T) {
	t.Parallel()
	const longReason = 300 + plan.MostReasons*(2*steprecord.TaskIDMax+len(" needs , "))
	const perLongKind = (plan.MostReasons + 1) * (2*longReason + steprecord.TaskIDMax + 50)
	longID := strings.Repeat("a", 900<<10)
	const tasks = 40_000
	unresolved := make([]dispatch.DocumentBlock, tasks)
	for i := range unresolved {
		id := fmt.Sprintf("t%05d", i)
		unresolved[i] = needing(authoredPlanBlock(id, "implementer"), "missing")
		unresolved[i].BlockID = "LEGION-208/plan-md#" + id + "@1"
	}
	outside := make([]PlanReason, plan.MostReasons)
	for i := range outside {
		outside[i] = PlanReason{Task: fmt.Sprintf("t%05d", i), Reason: "a task names a prerequisite or parent outside its selected plan"}
	}
	for _, tc := range []struct {
		name    string
		blocks  []dispatch.DocumentBlock
		bound   int
		cut     string
		reasons []PlanReason
	}{
		{"a task whose id is 900 KB", []dispatch.DocumentBlock{taskBlock(longID, "tester:k tester:k")},
			perLongKind, fmt.Sprintf("… (cut from %d bytes)", len(longID)), nil},
		{"40,000 tasks of one role each with a need outside the plan", unresolved, perLongKind, "", outside},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, statuses := planHarness(t)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			statuses.givePlan(planDoc, 1, tc.blocks...)

			answer := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1)
			size := answer.Body.Len()
			t.Logf("%s: answered %d in %d bytes, the bound %d", tc.name, answer.Code, size, tc.bound)
			if answer.Code != http.StatusConflict || size > tc.bound {
				t.Fatalf("%s is answered %d in %d bytes, want 409 in at most %d", tc.name, answer.Code, size, tc.bound)
			}
			var refusal PlanRefusal
			decodeInto(t, answer, &refusal)
			if refusal.Code != "PLAN_REFUSED" {
				t.Fatalf("refusal code %s, want PLAN_REFUSED", refusal.Code)
			}
			if !strings.Contains(refusal.Error, tc.cut) {
				t.Errorf("the sentence holds no mark %q of a value quoted in part: %.3000s", tc.cut, refusal.Error)
			}
			if tc.reasons != nil && !reflect.DeepEqual(refusal.Reasons, tc.reasons) {
				t.Errorf("the refusal gives the reasons %.3000v, want the first %d tasks each refused for its need outside the plan", refusal.Reasons, plan.MostReasons)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("a refused registration recorded %#v, want nothing", got)
			}
		})
	}
}

var (
	plantedUser = strings.Repeat("planted-reader-", 20)
	plantedURL  = "https://" + plantedUser + "@h.example/" + strings.Repeat("p", 200)
	redactedURL = redact.URLCredentials(plantedURL)
)

func credentialIn(text string) string {
	for at := 0; at+6 <= len(plantedUser); at++ {
		if part := plantedUser[at : at+6]; strings.Contains(text, part) {
			return part
		}
	}
	return ""
}

func TestRegisterPlanQuotesNoByteOfAURLsCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		blocks []dispatch.DocumentBlock
		want   string
	}{
		{"dependency", []dispatch.DocumentBlock{needing(authoredPlanBlock("a", "implementer"), plantedURL)}, "a task names a prerequisite or parent outside its selected plan"},
		{"pull request", []dispatch.DocumentBlock{func() dispatch.DocumentBlock {
			block := authoredPlanBlock("a", "reviewer")
			block.Attributes["pull_request"] = "https://" + plantedUser + "@github.com/acme/widgets/pull/21"
			return block
		}()}, "pull_request needs a GitHub pull request URL"},
		{"task ID", []dispatch.DocumentBlock{authoredPlanBlock(plantedURL, "implementer")}, "id outside the form of a task id"},
		{"same task and role ID", []dispatch.DocumentBlock{roleBlock(plantedURL, plan.TypeReview), authoredPlanBlock(plantedURL, "reviewer")},
			"so it names no one block"},
		{"legacy role token", []dispatch.DocumentBlock{taskBlock("a", plantedURL)}, "is neither a role nor a role:key"},
		{"legacy agent key", []dispatch.DocumentBlock{taskBlock("a", "implementer reviewer:"+plantedURL)}, "is neither a role nor a role:key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, d := authoredPlanHarness(t)
			grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
			d.giveAuthoredPlan(planDoc, 1, tc.blocks...)
			answer := registerPlan(h, grant, typedPlanIssue, planDoc, 1)
			body := answer.Body.String()
			if answer.Code != http.StatusConflict || !strings.Contains(body, "PLAN_REFUSED") || !strings.Contains(body, tc.want) {
				t.Fatalf("credential-bearing input answered %d, want a refusal explaining %s", answer.Code, tc.want)
			}
			if credentialIn(body) != "" {
				t.Fatal("the refusal exposed a fragment of the URL credential")
			}
			if tc.name != "dependency" && tc.name != "pull request" && !strings.Contains(body, redactedURL[:plan.MostQuotedBytes-len("reviewer:")]) {
				t.Fatal("the refusal omitted the safe prefix of the malformed input")
			}
			if len(d.requests) != 0 || d.snapshots[typedPlanIssue] != nil {
				t.Fatal("credential-bearing input reached Dispatch selection")
			}
			assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
		})
	}
}

func TestRegisterPlanAnswersTheWorkflowsRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		reason string
	}{
		{http.StatusConflict, "the recorded plan experiment allows task text edits only"},
		{http.StatusBadRequest, "task a workspace must be issue, worktree or pod"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			h, facts, d := authoredPlanHarness(t)
			grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
			d.giveAuthoredPlan(planDoc, 1, authoredPlanBlock("a", "implementer"))
			requireRegisteredPlan(t, registerPlan(h, grant, typedPlanIssue, planDoc, 1), 1, "a")
			held := requireSelectedVersion(t, d, typedPlanIssue, planDoc, 1)
			edited := authoredPlanBlock("a", "reviewer")
			edited.Attributes["workspace"] = "invalid"
			d.giveAuthoredPlan(planDoc, 2, edited)
			d.selectPlan = func(request planSelection, _ *dispatch.WorkflowPlan) (*dispatch.WorkflowPlan, error) {
				if request.write.PlanDocument.Version != 2 || request.id != held.ID {
					t.Fatalf("unexpected plan selection request: %+v", request)
				}
				return nil, &dispatch.Error{Status: tc.status, Message: tc.reason}
			}
			assertPlanRefused(t, registerPlan(h, grant, typedPlanIssue, planDoc, 2), PlanReason{Reason: tc.reason})
			if d.snapshots[typedPlanIssue] != held || len(d.requests) != 2 {
				t.Fatal("Dispatch's refusal changed the held plan")
			}
			assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
		})
	}
}

func TestRegisterPlanRelaysDispatchAttestationRefusalOnce(t *testing.T) {
	t.Parallel()
	h, facts, d := authoredPlanHarness(t)
	architect := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect)
	const attempt = "held-plan-attempt"
	d.workflow = dispatch.WorkflowSnapshot{
		Issue: typedPlanIssue, Project: "LEGION",
		PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Attempt: attempt},
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, Task: "@plan", Current: true}},
	}
	d.giveAuthoredPlan(planDoc, 1, authoredPlanBlock("work", "implementer"))
	const reason = "plan input: no task checks work. Add a task whose attests names work."
	d.selectPlan = func(request planSelection, _ *dispatch.WorkflowPlan) (*dispatch.WorkflowPlan, error) {
		if request.write.PlanAttempt != attempt || request.write.ArchitectSession != architect.session {
			t.Fatalf("Dispatch did not receive the held plan attempt and architect's session: %+v", request.write)
		}
		return nil, &dispatch.Error{Status: http.StatusBadRequest, Code: "PLAN_INPUT", Message: reason}
	}
	assertPlanRefused(t, registerPlan(h, architect.grant(t), typedPlanIssue, planDoc, 1), PlanReason{Reason: reason})
	if len(d.requests) != 1 || d.snapshots[typedPlanIssue] != nil {
		t.Fatalf("the refusal must leave one selection request and no selected plan: %+v", d.requests)
	}
	var notices int
	if err := h.store.Pool().QueryRow(t.Context(),
		`select count(*) from outbox where issue = $1 and kind = 'notice'`, typedPlanIssue).Scan(&notices); err != nil || notices != 0 {
		t.Fatalf("the synchronous refusal left %d additional notices (%v)", notices, err)
	}
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}

func TestAPlanGivenBeforeTheWorkStartsIsTheFirstStep(t *testing.T) {
	t.Parallel()
	h, facts, statuses := authoredPlanHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	seedIssueAt(t, h, "LEGION-500", phase.Admitted)
	root, otherRoot := "LEGION-208", "LEGION-299"
	statuses.issues = map[string]dispatch.Issue{
		"LEGION-208": {Key: "LEGION-208", Status: "todo", LastSeq: 7},
		"LEGION-209": {Key: "LEGION-209", Status: "backlog", Parent: &root},
		"LEGION-211": {Key: "LEGION-211", Status: "in_progress", Parent: &root},
		"LEGION-299": {Key: "LEGION-299", Status: "todo"},
		"LEGION-300": {Key: "LEGION-300", Status: "backlog", Parent: &otherRoot},
	}
	statuses.giveAuthoredPlan(planDoc, 4, authoredPlanBlock("a", "implementer"))
	statuses.giveAuthoredPlan(childDoc, 1, authoredPlanBlock("a", "implementer"))

	if recorder := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4); recorder.Code != http.StatusOK {
		t.Fatalf("register the root's plan = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if recorder := registerPlan(h, architect.grant(t), "LEGION-209", childDoc, 1); recorder.Code != http.StatusOK {
		t.Fatalf("register the unreleased child's plan = %d %s, want 200", recorder.Code, recorder.Body)
	}
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-300", childDoc, 1), http.StatusForbidden, "ISSUE_OUTSIDE_TREE",
		"LEGION-300 is outside the architect tree LEGION-208")
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-404", childDoc, 1), http.StatusNotFound, "ISSUE_NOT_FOUND",
		"LEGION-404 is not a Dispatch issue")
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-211", childDoc, 1), http.StatusConflict, "ISSUE_ALREADY_RELEASED",
		"LEGION-211 is in_progress in Dispatch and the daemon holds no record of it; a plan for an issue that the daemon has not recorded is registered only while the issue is triage, backlog, icebox or todo")
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-500", childDoc, 1), http.StatusForbidden, "ISSUE_OUTSIDE_TREE",
		"issue is outside the architect tree")

	parent := requireSelectedVersion(t, statuses, root, planDoc, 4)
	child := requireSelectedVersion(t, statuses, "LEGION-209", childDoc, 1)
	if len(statuses.requests) != 2 || parent.ID == child.ID || parent.Generation != 1 || child.Generation != 1 {
		t.Fatalf("selected parent %+v and unreleased child %+v from %d writes", parent, child, len(statuses.requests))
	}
	assertNoPositionalRegistration(t, h, facts, root)
	assertNoPositionalRegistration(t, h, facts, "LEGION-209")
}

func TestAPlanOfAnEarlierOwnerIsNotTaken(t *testing.T) {
	t.Parallel()
	h, facts, statuses := authoredPlanHarness(t)
	earlier := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	root := "LEGION-208"
	statuses.issues = map[string]dispatch.Issue{
		"LEGION-208": {Key: "LEGION-208", Status: "todo", LastSeq: 7},
		"LEGION-209": {Key: "LEGION-209", Status: "backlog", Parent: &root},
	}
	for version := 1; version <= 3; version++ {
		statuses.giveAuthoredPlan(childDoc, version, authoredPlanBlock("a", "implementer"))
	}
	if recorder := registerPlan(h, earlier.grant(t), "LEGION-209", childDoc, 1); recorder.Code != http.StatusOK {
		t.Fatalf("the first owner's plan = %d %s, want 200", recorder.Code, recorder.Body)
	}

	seedIssueAt(t, h, "LEGION-209", phase.Admitted)
	owner := newLiveClaim(t, h, "LEGION-209", claim.RoleArchitect)
	if recorder := registerPlan(h, owner.grant(t), "LEGION-209", childDoc, 2); recorder.Code != http.StatusOK {
		t.Fatalf("the new owner's plan = %d %s, want 200", recorder.Code, recorder.Body)
	}
	held := requireSelectedVersion(t, statuses, "LEGION-209", childDoc, 2)
	answer := registerPlan(h, earlier.grant(t), "LEGION-209", childDoc, 3)
	if len(statuses.requests) != 2 || statuses.snapshots["LEGION-209"] != held {
		t.Errorf("former owner changed selected version %d to %d via %d writes", *held.Version, *statuses.snapshots["LEGION-209"].Version, len(statuses.requests))
	}
	refusedSaying(t, answer, http.StatusForbidden, "ISSUE_OUTSIDE_TREE", "issue is outside the architect tree")
	assertNoPositionalRegistration(t, h, facts, "LEGION-209")
}

func seedMember(t *testing.T, h *harness, key, tree string) {
	t.Helper()
	seedMemberUnder(t, h, key, tree, tree)
}

func seedMemberUnder(t *testing.T, h *harness, key, tree, parent string) {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(context.Background(), tx, record.NewStore(), record.Issue{
			Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree, Project: testProject, Title: key,
			Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "in_progress",
		})

	}); err != nil {
		t.Fatalf("seed %s in the tree %s: %v", key, tree, err)
	}
}

func TestAnArchitectWhoseIssueLeftTheTreeOwnsNoIssueOfIt(t *testing.T) {
	t.Parallel()
	h, facts, statuses := authoredPlanHarness(t)
	seedMember(t, h, "LEGION-211", "LEGION-208")
	seedMemberUnder(t, h, "LEGION-209", "LEGION-208", "LEGION-211")
	sub := newLiveClaimIn(t, h, "LEGION-208", "LEGION-211", claim.RoleArchitect)
	root := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	for version := 1; version <= 3; version++ {
		statuses.giveAuthoredPlan(childDoc, version, authoredPlanBlock("a", "implementer"))
	}
	if recorder := registerPlan(h, sub.grant(t), "LEGION-209", childDoc, 1); recorder.Code != http.StatusOK {
		t.Fatalf("the sub-architect's plan while its issue stands in the tree = %d %s, want 200", recorder.Code, recorder.Body)
	}

	seedIssueAt(t, h, "LEGION-211", phase.Admitted)
	refusedSaying(t, registerPlan(h, sub.grant(t), "LEGION-209", childDoc, 2), http.StatusForbidden, "ISSUE_OUTSIDE_TREE",
		"issue is outside the architect tree")
	if recorder := registerPlan(h, root.grant(t), "LEGION-209", childDoc, 3); recorder.Code != http.StatusOK {
		t.Fatalf("the root's architect's plan = %d %s, want 200", recorder.Code, recorder.Body)
	}

	requireSelectedVersion(t, statuses, "LEGION-209", childDoc, 3)
	if len(statuses.requests) != 2 || statuses.requests[0].write.PlanDocument.Version != 1 || statuses.requests[1].write.PlanDocument.Version != 3 {
		t.Fatalf("unexpected plan selections: %+v", statuses.requests)
	}
	assertNoPositionalRegistration(t, h, facts, "LEGION-209")
}

func ownerKeyedSteps(role string, typ plan.Type) string {
	if typ == plan.TypeImplementation {
		return role + ":owner reviewer"
	}
	attester := "tester"
	if role == attester {
		attester = "reviewer"
	}
	return "implementer " + role + ":owner " + attester
}

func TestEachPlanThisReleaseDoesNotCarryOutYetIsRefused(t *testing.T) {
	t.Parallel()
	h, facts, statuses := authoredPlanHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	type family struct{ name, steps string }
	roles := plan.BuiltinRoles()
	names := make([]string, 0, len(roles))
	for name := range roles {
		names = append(names, name)
	}
	slices.Sort(names)
	var families []family
	for _, name := range names {
		if name != "acceptance" {
			families = append(families, family{name: "the key owner on " + name, steps: ownerKeyedSteps(name, roles[name].Type)})
		}
	}
	families = append(families,
		family{name: "acceptance with no key", steps: "implementer reviewer acceptance"},
		family{name: "acceptance with another key", steps: "implementer reviewer acceptance:x"},
		family{name: "no step implementer", steps: "tester"},
		family{name: "a review step before any implementer", steps: "reviewer implementer tester"},
		family{name: "an acceptance with no step before it", steps: "acceptance"},
	)
	for i, family := range families {
		statuses.givePlan(planDoc, i+1, taskBlock("a", family.steps))
	}
	for i, family := range families {
		answer := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, i+1)
		if answer.Code != http.StatusConflict {
			t.Errorf("register %s (%s) = %d %s, want 409", family.name, family.steps, answer.Code, answer.Body)
			continue
		}
		var refusal PlanRefusal
		decodeInto(t, answer, &refusal)
		if !slices.ContainsFunc(refusal.Reasons, func(reason PlanReason) bool {
			return reason.Reason == "Give each runnable task one role and name its prerequisites in needs."
		}) {
			t.Errorf("register %s (%s) is refused with %+v, want the typed authoring rule", family.name, family.steps, refusal)
		}
	}
	if len(statuses.requests) != 0 || statuses.snapshots[typedPlanIssue] != nil {
		t.Fatal("fresh positional plans reached selection")
	}
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}

func TestRegisterPlanRefusesAJoinUntilJoinsAreEnabled(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the staged registration proof")
	}
	for _, joined := range []string{"tester+reviewer", "reviewer+tester"} {
		t.Run(joined, func(t *testing.T) {
			const issue = "LEGION-208"
			h, facts, client := taskRegistrationHarness(t)
			grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
			client.givePlan(planDoc, 1, taskBlock("a", "implementer "+joined+" acceptance:owner"))
			client.givePlan(planDoc, 2, taskBlock("a", "implementer "+strings.ReplaceAll(joined, "+", " ")+" acceptance:owner"))
			for _, version := range []int{1, 2} {
				assertPlanRefused(t, registerPlan(h, grant, issue, planDoc, version),
					PlanReason{Reason: "Give each runnable task one role and name its prerequisites in needs."})
				if client.writes != 0 || client.snapshot.Plan != nil {
					t.Fatalf("positional version %d wrote a selected plan: %+v", version, client.snapshot.Plan)
				}
			}
			assertNoPositionalRegistration(t, h, facts, issue)
		})
	}
}

func TestRegisterPlanWithholdsTokenShapedConfiguredModels(t *testing.T) {
	t.Parallel()
	pasted := "ghp" + "_" + "Qm4Vt8Lz2Wc6Rk0Jh5Nx3Bd7Gp9Fs1Yu2Ae4Ti"
	deployment := (config.Config{Models: []string{"m-one", pasted, "provider/gpt-4o"}}).Deployment()
	h, facts, d := authoredPlanHarness(t, func(o *Options) { o.Deployment = deployment })
	grant := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	role := roleBlock("prober", plan.TypeTesting)
	role.Attributes["model"] = "m-missing"
	d.giveAuthoredPlan(planDoc, 1, role, authoredPlanBlock("a", "prober"))
	answer := registerPlan(h, grant, typedPlanIssue, planDoc, 1)
	body := answer.Body.String()
	requireRegisteredPlan(t, answer, 1, "a")
	if selected := requireSelectedVersion(t, d, typedPlanIssue, planDoc, 1); len(selected.Tasks) != 1 || selected.Tasks[0].Model != "m-missing" {
		t.Fatal("the selected plan lost the requested model before launch")
	}
	for i := 0; i+8 <= len(pasted); i++ {
		if strings.Contains(body, pasted[i:i+8]) {
			t.Fatal("the response exposed a fragment of an unrelated configured model")
		}
	}
	assertNoPositionalRegistration(t, h, facts, typedPlanIssue)
}
