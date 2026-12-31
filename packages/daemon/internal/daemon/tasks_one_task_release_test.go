package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

var defaultStepsAtTesting = leftIssue{source: record.PlanSourceDefault, task: stepplan.DefaultTask,
	steps: []string{"implementer", "tester", "reviewer"}, place: 2}

func TestAnIssueThatRunsAtTheReleaseKeepsItsWorkingCopy(t *testing.T) {
	t.Parallel()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), defaultStepsAtTesting)
	want := r.issuesCopy()
	stage, err := store.ReadTaskWorkflowImport(t.Context(), r.st.Pool(), r.key)
	if err != nil || stage.ID == "" || stage.Imported {
		t.Fatalf("read the staged release import: %+v, %v", stage, err)
	}
	type retainedPhase struct {
		Role claim.Role `json:"role"`
		Task string     `json:"entry_task"`
	}
	var source struct {
		Phases []retainedPhase `json:"phases"`
	}
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(source.Phases, func(row retainedPhase) bool {
		step, ok := taskStepOf(shimwire.Prompt{Message: row.Task})
		return ok && row.Role == claim.RoleTester && step.phase == string(phase.Testing) && step.place == 2 && step.copy() == want
	}) {
		t.Fatalf("the import did not retain the predecessor tester's exact entry on %+v: %+v", want, source.Phases)
	}

	client := typedPlanDispatchClient(t, r.cfg)
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: client, outbox: &outbox{}, engine: new(workflow.Engine),
		dispatchProject: r.cfg.Project, log: quietLogger()}
	if err := w.prepareTaskWorkflow(t.Context(), r.key); err != nil {
		t.Fatalf("import the released workflow: %v", err)
	}
	view := readTypedPlan(t, client, r.key)
	if view.Plan == nil || len(view.Plan.Tasks) != 3 {
		t.Fatalf("the older implementation, test and review did not become three selected tasks: %+v", view.Plan)
	}
	implementation, tester, reviewer := view.Plan.Tasks[0], view.Plan.Tasks[1], view.Plan.Tasks[2]
	if implementation.Role != "implementer" || tester.Role != "tester" || reviewer.Role != "reviewer" ||
		!slices.Equal(tester.Needs, []string{implementation.ID}) || !slices.Equal(reviewer.Needs, []string{tester.ID}) ||
		!slices.Equal(reviewer.Attests, []string{implementation.ID}) {
		t.Fatalf("the imported graph lost the predecessor's ordered implementation, test and review: %+v", view.Plan.Tasks)
	}
	if head := r.repo.Head(t, want.branch); head == "" || r.openPullOf(want.branch) != r.number {
		t.Fatalf("the released working copy %s did not keep a head and open pull request %d", want.branch, r.number)
	}

	if given, want := r.branchesGiven(), []string{claim.IssueBranch(r.key) + " one task"}; !slices.Equal(given, want) {
		t.Fatalf("plan_branches holds %v for %s, want %v alone, the issue's branch the upgrade gave as to a plan of one task: no name is given", given, r.key, want)
	}
	if queued := r.queued(); slices.Contains(queued, "task_branch") {
		t.Fatalf("the outbox queued the rows %v for %s after the upgrade, want no task_branch row", queued, r.key)
	}
	if complete, err := store.ReadTaskWorkflowImport(t.Context(), r.st.Pool(), r.key); err != nil ||
		!complete.Imported || complete.ID != stage.ID {
		t.Fatalf("import receipt did not settle the staged release %s: %+v, %v", stage.ID, complete, err)
	}
}

func TestAnIssueOfOneTaskGoesOnAcrossTheRelease(t *testing.T) {
	t.Parallel()
	ofTwoSteps := []string{"implementer", "reviewer"}
	for _, tc := range []struct {
		name string
		left leftIssue
	}{
		{"left at its step 1 of implementer reviewer", leftIssue{source: record.PlanSourceOwner, task: "a", steps: ofTwoSteps, place: 1}},
		{"left at its step 2 of implementer reviewer", leftIssue{source: record.PlanSourceOwner, task: "a", steps: ofTwoSteps, place: 2}},
		{"held at testing", leftIssue{source: defaultStepsAtTesting.source, task: defaultStepsAtTesting.task, steps: defaultStepsAtTesting.steps,
			place: defaultStepsAtTesting.place, held: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), tc.left)
			var kept workspaceState
			if tc.left.held {
				kept = r.podWithAnEditInProgress()
			}
			r.boot()
			r.meet(claim.RoleArchitect)
			r.resumedInItsSession(claim.RoleArchitect)
			if !tc.left.held {
				r.meet(tc.left.role())
				r.resumedInItsSession(tc.left.role())
			}
			r.resumedStep("the first resumed step of " + r.key)
			r.wentOnFromItsStep()
			if tc.left.held {
				r.retriedByOneNewWorker(kept)
			}
		})
	}
}

var (
	taskBriefPattern    = regexp.MustCompile(`\AWork on task (\S+) of (\S+) as (\S+)\.`)
	taskIdentityPattern = regexp.MustCompile(`(?m)^Task report identity: (\{.*\})$`)
)

// resumedStep takes the first task a role gets after the boot. The task workflow sends it as the
// Dispatch task brief (renderTaskLaunchBrief), and its report identity names the attempt. The
// import made that attempt from a run of the release before, so the attempt names the run's task
// and place.
func (r *leftIssueRig) resumedStep(what string) {
	r.t.Helper()
	for {
		c, prompt := r.nextPrompt(what)
		step, ok := r.briefStepOf(prompt)
		if !ok {
			r.passOver(c, prompt)
			continue
		}
		r.take(c, prompt, step)
		return
	}
}

func (r *leftIssueRig) briefStepOf(prompt shimwire.Prompt) (taskStep, bool) {
	r.t.Helper()
	brief := taskBriefPattern.FindStringSubmatch(prompt.Message)
	identity := taskIdentityPattern.FindStringSubmatch(prompt.Message)
	if brief == nil || identity == nil || brief[2] != r.key {
		return taskStep{}, false
	}
	var told struct {
		Run   string `json:"run"`
		Phase string `json:"phase"`
	}
	if err := json.Unmarshal([]byte(identity[1]), &told); err != nil {
		r.t.Fatalf("read the report identity of the brief %q: %v", prompt.Message, err)
	}
	step := taskStep{text: prompt.Message, task: brief[1], phase: told.Phase}
	if attempt, found := r.importedAttempt(told.Run); found {
		step.task, step.place = attempt.LegacyTask, attempt.LegacyPlace
	}
	return step, true
}

func (r *leftIssueRig) importedAttempt(id string) (dispatch.TaskImportAttempt, bool) {
	r.t.Helper()
	stage, err := store.ReadTaskWorkflowImport(context.Background(), r.st.Pool(), r.key)
	if err != nil {
		r.t.Fatalf("read the import of %s: %v", r.key, err)
	}
	var input dispatch.TaskWorkflowImport
	if len(stage.Payload) != 0 {
		if err := json.Unmarshal(stage.Payload, &input); err != nil {
			r.t.Fatalf("decode the import of %s: %v", r.key, err)
		}
	}
	i := slices.IndexFunc(input.Attempts, func(a dispatch.TaskImportAttempt) bool { return a.ID == id })
	if i < 0 {
		return dispatch.TaskImportAttempt{}, false
	}
	return input.Attempts[i], true
}

func (r *leftIssueRig) branchesGiven() []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select branch, one_task from plan_branches where issue = $1 order by generation, branch`, r.key)
	if err != nil {
		r.t.Fatalf("read the names given for %s: %v", r.key, err)
	}
	defer rows.Close()
	var given []string
	for rows.Next() {
		var branch string
		var oneTask bool
		if err := rows.Scan(&branch, &oneTask); err != nil {
			r.t.Fatal(err)
		}
		if oneTask {
			branch += " one task"
		}
		given = append(given, branch)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return given
}

func (r *leftIssueRig) wentOnFromItsStep() {
	r.t.Helper()
	left := r.left
	if len(r.walked) == 0 {
		r.t.Fatalf("the walk took no step of %s", r.key)
	}
	var taken []string
	for _, step := range r.walked {
		taken = append(taken, fmt.Sprintf("%s step %d by %s", step.phase, step.place, step.token))
	}
	first, worker := r.walked[0], r.token(left.role())
	byWorker, want := first.token == worker, "by "+string(worker)
	if left.held {
		byWorker, want = first.token != worker, "by a new worker, not by the failed claim "+string(worker)
	}
	if first.task != left.task || first.phase != string(left.stands()) || first.place != left.place || !byWorker {
		r.t.Fatalf("%s, left at its step %d (%s) by the release before, went on from %s step %d of task %s by %s: want from its step %d %s. The steps taken: %v",
			r.key, left.place, left.stands(), first.phase, first.place, first.task, first.token, left.place, want, taken)
	}
	for _, step := range r.walked {
		if step.place != 0 && step.place < left.place {
			r.t.Fatalf("%s, left at its step %d by the release before, started again at its step %d (%s): want it to go on from its step %d. The steps taken: %v",
				r.key, left.place, step.place, step.phase, left.place, taken)
		}
	}
}

const heldRetryQuiet = 10 * time.Second

func (r *leftIssueRig) retriedByOneNewWorker(kept workspaceState) {
	r.t.Helper()
	worker, failed := r.walked[0].token, r.token(r.left.role())
	starts := func() []string {
		var got []string
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim != r.token(claim.RoleArchitect) {
				got = append(got, strings.TrimSpace(call.Method+" "+string(call.Spec.Claim)+" "+call.Spec.ResumeSessionFile))
			}
		}
		return got
	}
	want := []string{"Spawn " + string(worker)}
	if got := starts(); !slices.Equal(got, want) {
		r.t.Fatalf("the daemon started %v for %s, whose %s's claim %s failed before the release: want %v alone, one new worker in a new session, and no start of the failed claim or of its session %s",
			got, r.key, r.left.role(), failed, want, r.sessions[r.left.role()])
	}
	if testwait.Holds(heldRetryQuiet, 100*time.Millisecond, func() bool { return !slices.Equal(starts(), want) }) {
		r.t.Fatalf("after %s's step began, the daemon started %v for %s: want %v alone, no second start", worker, starts(), r.key, want)
	}
	var spec runtime.SpawnSpec
	for _, call := range r.rt.Calls() {
		if call.Method == "Spawn" && call.Spec.Claim == worker {
			spec = call.Spec
		}
	}
	if spec.Issue != r.key || spec.Repository != r.issueRepo() {
		r.t.Fatalf("the new worker %s was launched for the issue %q of %q, want %s of %s, whose workspace holds the failed worker's edit",
			worker, spec.Issue, spec.Repository, r.key, r.issueRepo())
	}
	pod := "pod-1-" + strings.ToLower(r.key)
	launches, created := r.podLaunches()
	at := slices.IndexFunc(launches, func(launch tasksPodLaunch) bool { return launch.claim == worker })
	if at < 0 || launches[at].pod != pod || !slices.Equal(created, []string{"sandbox-" + strings.ToLower(r.key) + " " + pod}) {
		r.t.Fatalf("the pods of %s are %v and their launches %+v: want the new worker %s launched in %s, the one pod the release before left",
			r.key, created, launches, worker, pod)
	}
	view := readTypedPlan(r.t, typedPlanDispatchClient(r.t, r.cfg), r.key)
	var placed *report.Placement
	if slot := slices.IndexFunc(view.Tasks, func(s dispatch.WorkflowTaskSlot) bool { return s.Role == string(r.left.role()) }); slot >= 0 {
		latest := uint64(0)
		for _, attempt := range view.Attempts {
			for _, launch := range attempt.Launches {
				if attempt.ID == view.Tasks[slot].Attempt && launch.Number > latest {
					latest, placed = launch.Number, launch.Placement
				}
			}
		}
	}
	if placed == nil || placed.Workspace != "issue" {
		r.t.Fatalf("Dispatch places the latest launch of the %s's task of %s at %+v: want the issue's own workspace, where the failed worker left its edit",
			r.left.role(), r.key, placed)
	}
	dir, err := sandbox.WorkspaceDir(spec.Repository, spec.Issue)
	if err != nil {
		r.t.Fatal(err)
	}
	r.pod.mu.Lock()
	opened := slices.Clone(r.pod.runs)
	r.pod.mu.Unlock()
	for _, run := range opened {
		if strings.HasPrefix(run, string(worker)+" ") && !strings.HasSuffix(run, " -> "+dir) {
			r.t.Fatalf("the new worker opened the working copy %s: want it to work in %s, the workspace its launch names", run, dir)
		}
	}
	if got := r.workspaceStateIn(dir); got != kept {
		r.t.Fatalf("the workspace %s that the launch of the new worker %s of %s names holds %+v, want %+v, the work the failed worker left",
			dir, worker, r.key, got, kept)
	}
}
