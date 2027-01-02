package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheParentAndChildViewsShowTheChildsActualAttemptsThroughARetryAndPendingVerification runs one
// child issue, whose parent's plan binds a task to it, on the daemon and its controlled runtime
// against a scratch Dispatch. The child's work fails its review, runs once more and passes, and its
// production check is left with no result. After each step it reads what the parent's task list
// (the timeline of the parent's page) and the child's steps page show, and compares both with the
// child's canonical attempts and with the prompts the runtime's agents received.
func TestTheParentAndChildViewsShowTheChildsActualAttemptsThroughARetryAndPendingVerification(t *testing.T) {
	t.Parallel()
	v := newWorkflowViews(t)

	work := v.take(viewsWork, claim.RoleImplementer)
	v.part("the first work attempt runs on both pages", map[string][]viewsWant{
		viewsWork: {{work, ""}},
	})

	head := v.r.repo.Commit(t, claim.IssueBranch(v.child), map[string]string{"parse.txt": "first revision\n"}, "First parser revision")
	work.submit(t, v.client, report.Facts{Summary: "First parser revision", Commit: head, Body: "{}"})
	work.worker.endTurn()
	review := v.take(viewsReview, claim.RoleReviewer)
	v.part("the review runs on the reported work on both pages", map[string][]viewsWant{
		viewsWork:   {{work, "passed"}},
		viewsReview: {{review, ""}},
	})

	review.submit(t, v.client, report.Facts{Summary: "The parser produced incorrect output", Verdict: "fail",
		Commit: head, FailedTasks: []string{viewsWork}, Body: "{}"})
	review.worker.endTurn()
	retry := v.take(viewsWork, claim.RoleImplementer)
	v.part("the failed review and the one replacement of its work show on both pages", map[string][]viewsWant{
		viewsWork:   {{work, "passed"}, {retry, ""}},
		viewsReview: {{review, "failed"}},
	}, func(t *testing.T, view dispatch.WorkflowSnapshot) []string {
		replacement, found := taskAttemptOf(view, retry.start.Run)
		if !found || replacement.Previous != work.start.Run || replacement.FailureRound == "" || retry.worker.session != work.worker.session {
			return []string{fmt.Sprintf("the replacement %s follows %q in the failure round %q in session %s, want the failed work %s in a failure round, in the work's session %s",
				retry.start.Run, replacement.Previous, replacement.FailureRound, retry.worker.session, work.start.Run, work.worker.session)}
		}
		return nil
	})

	head = v.r.repo.Commit(t, claim.IssueBranch(v.child), map[string]string{"parse.txt": "corrected revision\n"}, "Corrected parser output")
	retry.submit(t, v.client, report.Facts{Summary: "Corrected parser output", Commit: head, Body: "{}"})
	retry.worker.endTurn()
	second := v.take(viewsReview, claim.RoleReviewer)
	second.submit(t, v.client, report.Facts{Summary: "The parser replacement passes review", Verdict: "pass", Commit: head, Body: "{}"})
	second.worker.endTurn()
	complete := map[string][]viewsWant{
		viewsWork:   {{work, "passed"}, {retry, "passed"}},
		viewsReview: {{review, "failed"}, {second, "passed"}},
	}
	v.part("the replacement completes the work on both pages", complete)

	v.part("both pages keep the production check pending", complete, v.pendingVerification)

	v.requireOneExecutionEach(work, review, retry, second)
}

const (
	viewsWork      = "work"
	viewsReview    = "review"
	viewsDelegated = "parser-workflow"
	viewsCheck     = "parser-production"
)

type workflowViews struct {
	t        *testing.T
	r        *tasksRig
	client   *dispatch.HTTPClient
	parent   string
	child    string
	evidence string
}

type viewsWant struct {
	task   attestationTask
	result string
}

type viewsTimelineRun struct {
	Role      string     `json:"role"`
	Attempt   int        `json:"attempt"`
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Result    *string    `json:"result"`
	SessionID string     `json:"session_id"`
}

type viewsParentPage struct {
	Timeline struct {
		Tasks []struct {
			Key      string     `json:"key"`
			IssueKey string     `json:"issue_key"`
			Done     *bool      `json:"done"`
			DoneAt   *time.Time `json:"done_at"`
		} `json:"tasks"`
		ChildIssues []struct {
			Key    string             `json:"key"`
			Status string             `json:"status"`
			Runs   []viewsTimelineRun `json:"runs"`
		} `json:"child_issues"`
	} `json:"timeline"`
}

type viewsChildPage struct {
	Tasks []struct {
		Task  string              `json:"task"`
		Steps []report.StepRecord `json:"steps"`
	} `json:"tasks"`
}

type viewsResults struct {
	Checks []struct {
		BlockID     string            `json:"block_id"`
		Results     []json.RawMessage `json:"results"`
		ResultCount int               `json:"result_count"`
		PassStands  struct {
			Answer string `json:"answer"`
		} `json:"pass_stands"`
	} `json:"checks"`
}

type viewsClose struct {
	State    string `json:"state"`
	Blockers []struct {
		Rule string   `json:"rule"`
		Keys []string `json:"keys"`
	} `json:"blockers"`
	Request *struct {
		Outcome string `json:"outcome"`
		Code    string `json:"code"`
	} `json:"request"`
}

type viewsParentChild struct {
	Key         string `json:"key"`
	Status      string `json:"status"`
	SubtreeDone *int   `json:"subtree_done"`
}

type viewsParentIssue struct {
	Children []viewsParentChild `json:"children"`
}

type viewsRead struct {
	canonical dispatch.WorkflowSnapshot
	parentRaw json.RawMessage
	childRaw  json.RawMessage
	parent    viewsParentPage
	child     viewsChildPage
}

func newWorkflowViews(t *testing.T) *workflowViews {
	t.Helper()
	var parent createdIssue
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": "Parser release",
			"spec": "The parser release, as its owner states it.\n"}, http.StatusCreated, &parent)
		r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]any{"parent": parent.Key}, http.StatusOK, nil)
	})
	v := &workflowViews{t: t, r: r, client: client, parent: parent.Key, child: r.key}
	if dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); dir != "" {
		v.evidence = filepath.Join(dir, "workflow-views")
		if err := os.MkdirAll(v.evidence, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	parentPlan := r.documentOf(v.parent, "plan.md", fmt.Sprintf(":::plan_task{#%s issue=\"dispatch://%s\"}\nBuild the parser in its existing issue.\n:::\n", viewsDelegated, v.child))
	if _, err := client.PutTaskPlan(t.Context(), v.parent, uuid.NewString(), dispatch.TaskPlanWrite{
		Generation: 1, Source: "owner", PlanDocument: &dispatch.PlanDocument{ArtifactID: parentPlan, Version: 1},
		Tasks: []dispatch.WorkflowTask{{ID: viewsDelegated, Role: "implementer", ChildIssue: v.child, Merges: new(false), Needs: []string{}}},
	}); err != nil {
		t.Fatalf("select the parent's plan that binds %s to %s: %v", viewsDelegated, v.child, err)
	}
	verification := r.document("verification.md", fmt.Sprintf(`:::check{#%s when="after_merge" subject="production" program="parser" surface="browser" run="Read the deployed parser output." negative_control="The incorrect parser output fails this check."}
The deployed parser returns the corrected output.
:::
`, viewsCheck))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	ref := "dispatch://" + v.child + "/artifact/plan-md#b-" + viewsWork
	artifact := r.document("plan.md", fmt.Sprintf(":::plan_task{#%s role=\"implementer\" merges=\"false\"}\nImplement the parser.\n:::\n\n:::plan_task{#%s role=\"reviewer\" needs=%[3]q attests=%[3]q}\nCheck the actual parser output.\n:::\n", viewsWork, viewsReview, ref))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the child's plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	return v
}

func (v *workflowViews) take(task string, role claim.Role) attestationTask {
	v.t.Helper()
	return takeAttestationTask(v.r, v.client, task, role, "", 0)
}

func (v *workflowViews) part(name string, want map[string][]viewsWant, checks ...func(*testing.T, dispatch.WorkflowSnapshot) []string) {
	v.t.Helper()
	var last viewsRead
	var problems []string
	passed := v.t.Run(name, func(t *testing.T) {
		if !testwait.Holds(5*time.Second, 100*time.Millisecond, func() bool {
			last = v.read(t)
			problems = v.compare(t, last, want)
			for _, check := range checks {
				problems = append(problems, check(t, last.canonical)...)
			}
			return len(problems) == 0
		}) {
			for _, problem := range problems {
				t.Error(problem)
			}
		}
		v.capture(t, name, last)
	})
	if !passed {
		v.t.Logf("the part %q failed; the story goes on so that each later reading is checked too", name)
	}
}

func (v *workflowViews) read(t *testing.T) viewsRead {
	t.Helper()
	var read viewsRead
	read.canonical = readTypedPlan(t, v.client, v.child)
	if err := v.r.personRead("/api/v2/issues/"+v.parent+"?include=timeline", &read.parentRaw); err != nil {
		t.Fatalf("read the parent's task list: %v", err)
	}
	if err := v.r.personRead("/api/v1/issues/"+v.child+"/steps", &read.childRaw); err != nil {
		t.Fatalf("read the child's steps page: %v", err)
	}
	if err := json.Unmarshal(read.parentRaw, &read.parent); err != nil {
		t.Fatalf("decode the parent's task list: %v", err)
	}
	if err := json.Unmarshal(read.childRaw, &read.child); err != nil {
		t.Fatalf("decode the child's steps page: %v", err)
	}
	return read
}

type viewsRow struct {
	Task    string
	Attempt int
	Session string
	Started string
	Ended   bool
	Result  string
}

func (row viewsRow) String() string {
	return fmt.Sprintf("%s#%d %s started %s ended %t result %q", row.Task, row.Attempt, row.Session, row.Started, row.Ended, row.Result)
}

func viewsStamp(at *time.Time) string {
	if at == nil {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func (v *workflowViews) compare(t *testing.T, read viewsRead, want map[string][]viewsWant) []string {
	t.Helper()
	var problems []string
	var canonical, child, parent []viewsRow
	childIDs := map[string][]string{}
	for _, task := range []string{viewsWork, viewsReview} {
		var attempts []dispatch.WorkflowAttempt
		for _, a := range read.canonical.Attempts {
			if a.Definition.ID == task {
				attempts = append(attempts, a)
			}
		}
		slices.SortFunc(attempts, func(a, b dispatch.WorkflowAttempt) int {
			return viewsTimeOf(a.StartedAt).Compare(viewsTimeOf(b.StartedAt))
		})
		wanted := want[task]
		if len(attempts) != len(wanted) {
			problems = append(problems, fmt.Sprintf("Dispatch holds %d attempts of %s, want the %d that the runtime's agents received", len(attempts), task, len(wanted)))
		}
		for i, a := range attempts {
			result := map[string]string{"pass": "passed", "fail": "failed"}[a.Decision]
			var session string
			var launches []uint64
			for _, launch := range a.Launches {
				launches = append(launches, launch.Number)
				session = launch.Session
			}
			if i < len(wanted) {
				w := wanted[i]
				if a.ID != w.task.start.Run || len(launches) != 1 || launches[0] != w.task.start.Launch || session != w.task.worker.session || result != w.result {
					problems = append(problems, fmt.Sprintf("Dispatch holds attempt %d of %s as %s with the launches %v in session %q and the result %q, want the received attempt %s, its one launch %d in session %s and the result %q",
						i+1, task, a.ID, launches, session, result, w.task.start.Run, w.task.start.Launch, w.task.worker.session, w.result))
				}
			}
			canonical = append(canonical, viewsRow{Task: task, Attempt: i + 1, Session: session, Started: viewsStamp(a.StartedAt), Ended: a.Report != nil, Result: result})
		}
	}
	for _, task := range read.child.Tasks {
		for _, step := range task.Steps {
			child = append(child, viewsRow{Task: step.Task, Attempt: step.Attempt, Session: step.Session, Started: viewsStamp(step.StartedAt), Ended: step.EndedAt != nil, Result: step.Result})
			childIDs[step.Task] = append(childIDs[step.Task], step.ID)
		}
	}
	roles := map[string]string{"implement": viewsWork, "review": viewsReview}
	childFound := false
	for _, issue := range read.parent.Timeline.ChildIssues {
		if issue.Key != v.child {
			continue
		}
		childFound = true
		for _, run := range issue.Runs {
			var result string
			if run.Result != nil {
				result = *run.Result
			}
			parent = append(parent, viewsRow{Task: roles[run.Role], Attempt: run.Attempt, Session: run.SessionID, Started: viewsStamp(run.StartedAt), Ended: run.EndedAt != nil, Result: result})
		}
	}
	if !childFound {
		problems = append(problems, fmt.Sprintf("the parent's task list names no child %s", v.child))
	}
	order := func(rows []viewsRow) []viewsRow {
		sorted := slices.Clone(rows)
		slices.SortFunc(sorted, func(a, b viewsRow) int {
			return strings.Compare(a.Task+fmt.Sprint(a.Attempt), b.Task+fmt.Sprint(b.Attempt))
		})
		return sorted
	}
	canonical, child, parent = order(canonical), order(child), order(parent)
	if !slices.Equal(parent, child) {
		problems = append(problems, fmt.Sprintf("the parent's task list and the child's steps page disagree on the child's attempts: the parent shows %v, the child shows %v", parent, child))
	}
	if !slices.Equal(child, canonical) {
		problems = append(problems, fmt.Sprintf("the child's steps page shows the attempts %v, want the canonical attempts %v", child, canonical))
	}
	if !slices.Equal(parent, canonical) {
		problems = append(problems, fmt.Sprintf("the parent's task list shows the child's attempts %v, want the canonical attempts %v", parent, canonical))
	}
	for task, wanted := range want {
		var ids []string
		for _, w := range wanted {
			ids = append(ids, w.task.start.Run)
		}
		if !slices.Equal(childIDs[task], ids) {
			problems = append(problems, fmt.Sprintf("the child's steps page identifies the attempts of %s as %v, want the received attempts %v", task, childIDs[task], ids))
		}
	}
	rows := map[string]bool{}
	for _, task := range read.parent.Timeline.Tasks {
		switch {
		case task.IssueKey == "" && task.Key == viewsDelegated:
			rows[viewsDelegated] = true
		case task.IssueKey == v.child:
			rows[task.Key] = true
		}
	}
	if !rows[viewsDelegated] || !rows[viewsWork] || !rows[viewsReview] {
		problems = append(problems, fmt.Sprintf("the parent's task list holds the rows %v, want its task %s and the child's tasks %s and %s linked to %s",
			rows, viewsDelegated, viewsWork, viewsReview, v.child))
	}
	return problems
}

func viewsTimeOf(at *time.Time) time.Time {
	if at == nil {
		return time.Time{}
	}
	return *at
}

func (v *workflowViews) pendingVerification(t *testing.T, view dispatch.WorkflowSnapshot) []string {
	var problems []string
	var closing viewsClose
	if err := v.r.personRead("/api/v2/issues/"+v.child+"/close", &closing); err != nil {
		return []string{fmt.Sprintf("read the child's close: %v", err)}
	}
	if closing.State != "open" || len(closing.Blockers) != 1 || closing.Blockers[0].Rule != "CLOSE_CHECK_PENDING" ||
		!slices.Equal(closing.Blockers[0].Keys, []string{viewsCheck}) ||
		closing.Request != nil && (closing.Request.Outcome != "refused" || closing.Request.Code != "CLOSE_CHECK_PENDING") {
		problems = append(problems, fmt.Sprintf("the child's close is %s with the blockers %+v and the request %+v, want open, held only by the pending check %s, and any close it was asked for refused for that check",
			closing.State, closing.Blockers, closing.Request, viewsCheck))
	}
	for _, set := range view.Checks {
		for _, check := range set.Checks {
			if check.State == "yes" {
				problems = append(problems, fmt.Sprintf("the canonical records hold a passing check %s at %s", check.ID, set.Head))
			}
		}
	}
	for issue, path := range map[string]string{v.child: "/api/v1/issues/" + v.child + "/results?results=standing", v.parent: "/api/v1/issues/" + v.parent + "/results?results=standing"} {
		var results viewsResults
		if err := v.r.personRead(path, &results); err != nil {
			problems = append(problems, fmt.Sprintf("read the verification of %s: %v", issue, err))
			continue
		}
		found := false
		for _, check := range results.Checks {
			found = found || check.BlockID == viewsCheck
			if len(check.Results) != 0 || check.ResultCount != 0 || check.PassStands.Answer != "no" {
				problems = append(problems, fmt.Sprintf("the verification page of %s shows %d results and a standing pass %q for %s, and the canonical records hold no result",
					issue, check.ResultCount, check.PassStands.Answer, check.BlockID))
			}
		}
		if issue == v.child && !found {
			problems = append(problems, fmt.Sprintf("the child's verification page lists no check %s", viewsCheck))
		}
	}
	var page viewsParentPage
	if err := v.r.personRead("/api/v2/issues/"+v.parent+"?include=timeline", &page); err != nil {
		return append(problems, fmt.Sprintf("read the parent's task list: %v", err))
	}
	for _, task := range page.Timeline.Tasks {
		if (task.Key == viewsDelegated && task.IssueKey == "" && (task.Done == nil || *task.Done || task.DoneAt != nil)) ||
			(task.IssueKey == v.child && task.DoneAt != nil) {
			problems = append(problems, fmt.Sprintf("the parent's task list shows %s of %q done (%v at %v) while the child's production check has no result",
				task.Key, task.IssueKey, task.Done, task.DoneAt))
		}
	}
	for _, issue := range page.Timeline.ChildIssues {
		if issue.Key == v.child && issue.Status == "done" {
			problems = append(problems, fmt.Sprintf("the parent's task list shows the child %s done while its production check has no result", v.child))
		}
	}
	var parent viewsParentIssue
	if err := v.r.personRead("/api/v1/issues/"+v.parent, &parent); err != nil {
		return append(problems, fmt.Sprintf("read the parent's issue: %v", err))
	}
	children := slices.IndexFunc(parent.Children, func(child viewsParentChild) bool { return child.Key == v.child })
	if children < 0 || parent.Children[children].Status == "done" || parent.Children[children].SubtreeDone == nil || *parent.Children[children].SubtreeDone != 0 {
		problems = append(problems, fmt.Sprintf("the parent's children are %+v, want %s listed with nothing of its subtree done", parent.Children, v.child))
	}
	owner := readTypedPlan(t, v.client, v.parent)
	slot := typedPlanSlot(t, owner, viewsDelegated)
	if slot.Attempt != "" || len(owner.Attempts) != 0 || slot.Child == nil || slot.Child.Issue != v.child || !slot.Child.Open || slot.State == "done" {
		problems = append(problems, fmt.Sprintf("the parent's task %s is %+v with the attempts %v, want no execution of its own and the open child %s it waits for",
			viewsDelegated, slot, owner.Attempts, v.child))
	}
	return problems
}

func (v *workflowViews) requireOneExecutionEach(tasks ...attestationTask) {
	t := v.t
	t.Helper()
	for _, task := range tasks {
		if starts := launchesOfToken(v.r.rt, task.worker.token); starts != 1 {
			t.Errorf("the runtime started %s, which ran attempt %s, %d times, want once", task.worker.token, task.start.Run, starts)
		}
	}
	if testwait.Holds(time.Second, 50*time.Millisecond, func() bool {
		v.r.attach(claim.RoleImplementer, claim.RoleReviewer)
		for _, c := range v.r.claims {
			select {
			case p := <-c.prompts:
				if strings.HasPrefix(p.Message, "Work on task ") {
					line, _, _ := strings.Cut(p.Message, "\n")
					t.Errorf("a second execution reached %s in session %s: %s", c.token, c.session, line)
					return true
				}
			default:
			}
		}
		return false
	}) {
		t.Errorf("a task of %s ran once more after its review passed", v.child)
	}
	for _, call := range v.r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == v.parent {
			t.Errorf("the runtime started %s as %s for the parent %s, which delegates its task to %s", call.Spec.Claim, call.Spec.Role, v.parent, v.child)
		}
	}
}

func (v *workflowViews) capture(t *testing.T, name string, read viewsRead) {
	t.Helper()
	var child, canonical []string
	for _, task := range read.child.Tasks {
		for _, step := range task.Steps {
			child = append(child, step.Task+"#"+fmt.Sprint(step.Attempt)+"="+step.ID)
		}
	}
	for _, a := range read.canonical.Attempts {
		if a.Definition.ID == viewsWork || a.Definition.ID == viewsReview {
			canonical = append(canonical, a.Definition.ID+"="+a.ID)
		}
	}
	var parent []string
	for _, issue := range read.parent.Timeline.ChildIssues {
		for _, run := range issue.Runs {
			parent = append(parent, fmt.Sprintf("%s#%d@%s", run.Role, run.Attempt, viewsStamp(run.StartedAt)))
		}
	}
	t.Logf("%s: the canonical attempts %v; the child's steps page %v; the parent's task list %v", name, canonical, child, parent)
	if v.evidence == "" {
		return
	}
	stage := strings.ReplaceAll(name, " ", "-")
	for page, body := range map[string]any{"parent-task-list": read.parentRaw, "child-steps": read.childRaw, "canonical": read.canonical} {
		encoded, err := json.MarshalIndent(body, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(v.evidence, stage+"-"+page+".json"), encoded, 0o644)
		}
		if err != nil {
			t.Errorf("keep the %s reading of %s: %v", page, name, err)
		}
	}
}
