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
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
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
	failedAtTesting := defaultStepsAtTesting
	failedAtTesting.failed = true
	for _, tc := range []struct {
		name string
		left leftIssue
	}{
		{"left at its step 1 of implementer reviewer", leftInImplementing},
		{"left at its step 2 of implementer reviewer", leftInReviewing},
		{"left at its step 2 of implementer reviewer on a branch with no pull request", leftIssue{source: leftInReviewing.source,
			task: leftInReviewing.task, steps: leftInReviewing.steps, place: leftInReviewing.place, noPull: true}},
		{"held at testing", leftIssue{source: defaultStepsAtTesting.source, task: defaultStepsAtTesting.task, steps: defaultStepsAtTesting.steps,
			place: defaultStepsAtTesting.place, held: true}},
		{"held at testing in its parent's tree", leftIssue{source: defaultStepsAtTesting.source, task: defaultStepsAtTesting.task,
			steps: defaultStepsAtTesting.steps, place: defaultStepsAtTesting.place, held: true, child: true}},
		{"failed at testing at its launch limit", failedAtTesting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), tc.left)
			failed := tc.left.failed || tc.left.held
			var kept workspaceState
			if failed {
				kept = r.podWithAnEditInProgress()
			}
			r.boot()
			r.meet(claim.RoleArchitect)
			r.resumedInItsSession(claim.RoleArchitect)
			by := r.token(tc.left.role())
			if failed {
				by = r.startedOnceByANewWorker(tc.left.role(), 0)
				r.resumedStep("the first resumed step of " + r.key)
				if tc.left.child {
					worker, found, err := r.st.ReadClaim(t.Context(), by)
					if err != nil || !found || worker.Tree == worker.Issue {
						t.Fatalf("the new tester is not in the parent's tree: %+v, found %t, error %v", worker, found, err)
					}
					launches, err := r.st.TaskProcessLaunches(t.Context(), by, worker.Generation)
					if err != nil || len(launches) != 1 {
						t.Fatalf("the new child tester started in session %s with %d launches bound to its process, want one: %v",
							worker.Session, len(launches), err)
					}
				}
			} else {
				r.meet(tc.left.role())
				r.resumedInItsSession(tc.left.role())
				_, step := r.nextStep("the first resumed step of " + r.key)
				if tc.left.role() == claim.RoleReviewer {
					r.namesTheRunsPull(step.text)
				}
			}
			r.wentOnFromItsStep(by)
			if failed {
				r.startedOnceByANewWorker(tc.left.role(), stepStartsQuiet)
				r.briefedOnce(stepStartsQuiet)
				r.retriedOnTheFailedWorkersEdit(by, kept)
			}
		})
	}
}

var assignedPull = regexp.MustCompile(`Assigned pull request: (\S+)#(-?\d+)\.`)

func (r *leftIssueRig) namesTheRunsPull(brief string) {
	r.t.Helper()
	var repo string
	var number int
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(pr_repo, ''), coalesce(pr_number, 0) from step_starts
		where issue = $1 and task = $2 and kind = 'step' and (attempt).place = $3`, r.key, r.left.task, r.left.place).Scan(&repo, &number); err != nil {
		r.t.Fatalf("read the pull request the upgrade gave the review run of %s: %v", r.key, err)
	}
	if number != r.number || number != 0 && !strings.EqualFold(repo, liveRepo) {
		r.t.Fatalf("the upgrade gave the review run of %s the pull request %s#%d, want the open pull request of its branch, %s#%d "+
			"(none when 0; 20261207052831_step_runs.up.sql:539)", r.key, repo, number, liveRepo, r.number)
	}
	var named []string
	for _, m := range assignedPull.FindAllStringSubmatch(brief, -1) {
		named = append(named, m[1]+"#"+m[2])
	}
	var want []string
	if number != 0 {
		want = []string{fmt.Sprintf("%s#%d", repo, number)}
	}
	if !slices.Equal(named, want) || strings.Contains(brief, "#0") {
		r.t.Fatalf("the resumed brief of the review of %s names the pull requests %v, want %v, the one its upgraded run holds: %q",
			r.key, named, want, brief)
	}
}

const stepStartsQuiet = 5 * time.Second

func (r *leftIssueRig) briefedOnce(quiet time.Duration) {
	r.t.Helper()
	first := r.walked[0]
	var again []string
	testwait.Holds(quiet, 50*time.Millisecond, func() bool {
		r.attach()
		for token, c := range r.claims {
			select {
			case prompt := <-c.prompts:
				if step, ok := r.briefStepOf(prompt); ok && step.task == first.task && step.phase == first.phase && step.place == first.place {
					again = append(again, string(token)+" in delivery "+prompt.DeliveryID)
				} else {
					r.queue = append(r.queue, takenPrompt{agent: c, prompt: prompt})
				}
			default:
			}
		}
		return len(again) > 0
	})
	if len(again) > 0 {
		r.t.Fatalf("after the walk the boot gave the brief of %s step %d of task %s again: to %v, want it given once, to %s",
			first.phase, first.place, first.task, again, first.token)
	}
}

func (r *leftIssueRig) startedOnceByANewWorker(role claim.Role, quiet time.Duration) claim.Token {
	r.t.Helper()
	failed := r.token(role)
	var starts []fake.Call
	read := func() {
		starts = starts[:0]
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role != claim.RoleArchitect {
				starts = append(starts, call)
			}
		}
	}
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool { read(); return len(starts) > 0 }) {
		r.t.Fatalf("the boot started no step of %s within %s", r.key, stepRecordsWait)
	}
	if quiet > 0 {
		testwait.Holds(quiet, 50*time.Millisecond, func() bool { read(); return len(starts) > 1 })
	}
	start := starts[0]
	if len(starts) != 1 || start.Method != "Spawn" || start.Spec.Role != role || start.Spec.Claim == failed || start.Spec.ResumeSessionFile != "" {
		var made []string
		for _, call := range starts {
			made = append(made, call.Method+" of "+string(call.Spec.Claim)+" ("+string(call.Spec.Role)+") in "+call.Spec.ResumeSessionFile)
		}
		r.t.Fatalf("the boot started steps of %s %d times (%v), want one Spawn of a new %s in a new session, not of %s, the claim the release before left failed",
			r.key, len(starts), made, role, failed)
	}
	return start.Spec.Claim
}

var (
	taskBriefPattern    = regexp.MustCompile(`\AWork on task (\S+) of (\S+) as (\S+)\.`)
	taskIdentityPattern = regexp.MustCompile(`(?m)^Task report identity: (\{.*\})$`)
)

func (r *leftIssueRig) resumedStep(what string) {
	r.t.Helper()
	bound := r.stepWait()
	end := time.Now().Add(bound)
	for {
		left := time.Until(end)
		if left <= 0 {
			r.t.Fatalf("no agent of %s was given %s within %s; the prompts before it: %v", r.key, what, bound, r.prompts)
		}
		c, prompt := r.nextPromptWithin(what, left)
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

func (r *leftIssueRig) wentOnFromItsStep(by claim.Token) {
	r.t.Helper()
	left := r.left
	if len(r.walked) == 0 {
		r.t.Fatalf("the walk took no step of %s", r.key)
	}
	var taken []string
	for _, step := range r.walked {
		taken = append(taken, fmt.Sprintf("%s step %d by %s", step.phase, step.place, step.token))
	}
	if first := r.walked[0]; first.task != left.task || first.phase != string(left.stands()) || first.place != left.place || first.token != by {
		r.t.Fatalf("%s, left at its step %d (%s) by the release before, went on from %s step %d of task %s by %s: want from its step %d by %s. The steps taken: %v",
			r.key, left.place, left.stands(), first.phase, first.place, first.task, first.token, left.place, by, taken)
	}
	for _, step := range r.walked {
		if step.place != 0 && step.place < left.place {
			r.t.Fatalf("%s, left at its step %d by the release before, started again at its step %d (%s): want it to go on from its step %d. The steps taken: %v",
				r.key, left.place, step.place, step.phase, left.place, taken)
		}
	}
}

func (r *leftIssueRig) retriedOnTheFailedWorkersEdit(worker claim.Token, kept workspaceState) {
	r.t.Helper()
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
	dir, err := rolestart.WorkspaceDir(spec.Repository, spec.Issue)
	if err != nil {
		r.t.Fatal(err)
	}
	if got := r.workspaceStateIn(dir); got != kept {
		r.t.Fatalf("the workspace %s that the launch of the new worker %s of %s names holds %+v, want %+v, the work the failed worker left",
			dir, worker, r.key, got, kept)
	}
}
