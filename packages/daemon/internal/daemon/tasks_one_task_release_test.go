package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
		{"held at testing in its parent's tree", leftIssue{source: defaultStepsAtTesting.source, task: defaultStepsAtTesting.task,
			steps: defaultStepsAtTesting.steps, place: defaultStepsAtTesting.place, held: true, child: true}},
		{"failed at testing at its launch limit", leftIssue{source: defaultStepsAtTesting.source, task: defaultStepsAtTesting.task,
			steps: defaultStepsAtTesting.steps, place: defaultStepsAtTesting.place, failed: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLeftIssueRig(t, tc.left)
			r.meet(claim.RoleArchitect)
			r.resumedInItsSession(claim.RoleArchitect)
			by := r.token(tc.left.role())
			if tc.left.failed {
				by = r.startedOnceByANewWorker(tc.left.role(), 0)
				r.resumedStep("the first resumed step of " + r.key)
			} else {
				r.meet(tc.left.role())
				r.resumedInItsSession(tc.left.role())
				if tc.left.child {
					worker, found, err := r.st.ReadClaim(t.Context(), by)
					if err != nil || !found || worker.Tree == worker.Issue || worker.Generation != 2 {
						t.Fatalf("the resumed tester is not in the parent's tree at generation 2: %+v, found %t, error %v", worker, found, err)
					}
					var launches []store.SavedTaskLaunch
					if !testwait.Holds(r.stepWait(), testwait.Poll, func() bool {
						launches, err = r.st.TaskProcessLaunches(t.Context(), by, worker.Generation)
						return err == nil && len(launches) == 1
					}) {
						t.Fatalf("the child tester resumed in session %s with %d imports bound to its process, want one: %v",
							worker.Session, len(launches), err)
					}
				}
				_, step := r.nextStep("the first resumed step of " + r.key)
				if tc.left.role() == claim.RoleReviewer &&
					(strings.Contains(step.text, "Assigned pull request:") || strings.Contains(step.text, "#0")) {
					t.Fatalf("the review run of %s recorded no pull request, but its resumed brief names one: %q", r.key, step.text)
				}
			}
			r.wentOnFromItsStep(by)
			if tc.left.failed {
				r.startedOnceByANewWorker(tc.left.role(), stepStartsQuiet)
				r.briefedOnce(stepStartsQuiet)
			}
		})
	}
}

func TestBootResumesAnImportedFailedTaskAfterTheRequeueWasCommitted(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	left := defaultStepsAtTesting
	left.held = true
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), left)
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: typedPlanDispatchClient(t, r.cfg), outbox: &outbox{},
		engine: new(workflow.Engine), dispatchProject: r.cfg.Project, log: quietLogger()}
	if err := w.prepareTaskWorkflow(ctx, r.key); err != nil {
		t.Fatalf("import the held task: %v", err)
	}
	token := r.token(claim.RoleTester)
	launches, err := r.st.TaskClaimLaunches(ctx, token)
	if err != nil || len(launches) != 1 {
		t.Fatalf("read the imported tester launch: got %d, error %v, want one", len(launches), err)
	}
	readClaim := func() supervise.Claim {
		t.Helper()
		c, found, err := r.st.ReadClaim(ctx, token)
		if err != nil || !found {
			t.Fatalf("read the stored tester %s: found %t, error %v", token, found, err)
		}
		return c
	}
	first, firstRuntime := newOutboxSupervisor(t, r.project, t.TempDir())
	onTheClaimsStore(first, r.st, false)
	first.deps.TaskClaim = r.st.HasTaskClaim
	unfinished, err := first.restore(ctx, []supervise.Claim{readClaim()})
	if err != nil {
		t.Fatalf("restore the failed tester: %v", err)
	}
	if len(unfinished) != 0 {
		t.Fatalf("the failed tester was already among unfinished launches %v", unfinished)
	}
	m, ok := first.Machine(token)
	if !ok {
		t.Fatalf("the first boot restored no tester machine for %s", token)
	}
	if requeued, err := m.ResumeImportedFailedTaskClaim(ctx, 1, func(ctx context.Context) (bool, error) {
		return r.st.ImportedLaunchOfAFailedClaim(ctx, launches[0])
	}); err != nil || !requeued {
		t.Fatalf("requeue the imported tester: requeued %t, error %v", requeued, err)
	}
	first.stop()
	if launched := launchesOf(firstRuntime, token); len(launched) != 0 {
		t.Fatalf("the first daemon made %d launches before the restart, want none", len(launched))
	}

	if c := readClaim(); c.State != supervise.StateQueued || c.Locator != nil || c.BootRelaunchOwed ||
		c.Session != r.sessions[claim.RoleTester] || c.Generation != 1 {
		t.Fatalf("the first boot did not leave the kept tester's requeue committed: %+v", c)
	}
	r.boot()
	r.meet(claim.RoleTester)
	r.resumedInItsSession(claim.RoleTester)
	r.nextStep("the tester's imported task after the restart")
	made := launchesOf(r.rt, token)
	wantFile := sessionFile(r.sessions[claim.RoleTester])
	if len(made) != 1 || made[0].Method != "Resume" || made[0].Spec.Generation != 2 || made[0].Spec.ResumeSessionFile != wantFile {
		t.Fatalf("the second boot made %+v, want one resume of %s at generation 2", made, wantFile)
	}
	if c := readClaim(); c.Locator == nil || c.Generation != 2 {
		t.Fatalf("the second boot did not retain the resumed tester's process: %+v", c)
	}
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	if testwait.Holds(3*time.Second, testwait.Poll, func() bool { return len(launchesOf(r.rt, token)) != 1 }) {
		t.Fatalf("the third boot started the tester again: %+v", launchesOf(r.rt, token))
	}
}

func TestAnImportedTesterEndsItsOwnAttemptAndStartsTheReviewer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		importHeld bool
	}{
		{name: "the import as it comes"},
		{name: "the import held until the test waits for its receipt", importHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			importedTesterEndsItsAttempt(t, tc.importHeld)
		})
	}
}

func importedTesterEndsItsAttempt(t *testing.T, importHeld bool) {
	natsURL := workflowNATS(t)
	left := defaultStepsAtTesting
	left.countedImplementer = true
	r := seedLeftIssueRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), left)
	branch := claim.IssueBranch(r.key)
	head := r.repo.Head(t, branch)
	r.repo.Identify(attestationRepositoryID)
	var pull struct {
		attestationPullObservation
		Title string `json:"title"`
	}
	r.hub(r.left.task, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, r.number), nil, http.StatusOK, &pull)
	if pull.ID == 0 || pull.Title == "" || pull.UpdatedAt.IsZero() || pull.Head.SHA != head {
		t.Fatalf("the retained pull %d does not identify its provider head %s: %+v", r.number, head, pull)
	}
	recordAttestationPull(r.tasksRig, attestationProvider(r.tasksRig), r.number, pull.ID, pull.Title, branch, head, r.repo.Head(t, "main"), pull.UpdatedAt)
	if importHeld {
		defer r.holdImport()()
	}
	r.boot()
	r.meet(claim.RoleArchitect)
	r.resumedInItsSession(claim.RoleArchitect)
	tester := r.meet(claim.RoleTester)
	r.resumedInItsSession(claim.RoleTester)
	r.converted()
	client := typedPlanDispatchClient(t, r.cfg)
	plan := readTypedPlan(t, client, r.key).Plan
	if plan == nil || len(plan.Tasks) != 3 || plan.Tasks[1].Role != "tester" || plan.Tasks[2].Role != "reviewer" {
		t.Fatalf("the import of %s did not keep its testing and review: %+v", r.key, plan)
	}
	identityOf := func(step walkedStep) reportTaskIdentity {
		t.Helper()
		got := taskIdentityPattern.FindStringSubmatch(step.text)
		var identity reportTaskIdentity
		if got == nil || json.Unmarshal([]byte(got[1]), &identity) != nil || identity.Run == "" ||
			identity.BindingID == "" || identity.Launch == 0 || identity.ReportWriteRoute != report.DurableWriteRoute {
			t.Fatalf("task for %s has no durable report identity: %s", step.token, step.text)
		}
		return identity
	}
	r.resumedStep("the imported tester's task")
	r.wentOnFromItsStep(tester.token)
	start := identityOf(r.walked[0])
	attempt, found := r.importedAttempt(start.Run)
	if !found || attempt.LegacyTask != defaultStepsAtTesting.task || attempt.LegacyPlace != defaultStepsAtTesting.place {
		t.Fatalf("the tester received attempt %+v (found %t), want its imported step %d of %s", attempt, found, defaultStepsAtTesting.place, defaultStepsAtTesting.task)
	}
	before := readTypedPlan(t, client, r.key)
	test := typedPlanSlot(t, before, plan.Tasks[1].ID)
	retained := attestationAttempt(t, before, start.Run)
	if len(retained.Inputs) != 1 || !retained.Inputs[0].Attests {
		t.Fatalf("the retained tester has inputs %+v, want the earlier implementation", retained.Inputs)
	}
	producer := attestationAttempt(t, before, retained.Inputs[0].Attempt)
	if producer.Report == nil || producer.Report.Commit != head || producer.Report.PullRequest == nil ||
		producer.Report.PullRequest.Repository != liveRepo || producer.Report.PullRequest.Number != r.number {
		t.Fatalf("the retained producer has report %+v, want %s pull %d at %s", producer.Report, liveRepo, r.number, head)
	}
	saved, present, err := r.st.LatestTaskLaunch(t.Context(), r.key, test.Key, start.Run)
	if err != nil || !present || test.Attempt != start.Run || saved.Launch != start.Launch ||
		saved.BindingID != start.BindingID || saved.Claim != tester.token || saved.Session != tester.session ||
		saved.ProcessLocator == nil || saved.ProcessGeneration == 0 {
		t.Fatalf("the imported tester received %+v with saved launch %+v (%v), want the selected attempt %s on %s", start, saved, err, test.Attempt, tester.token)
	}
	verification := r.document("verification.md", `:::check{#retained-proof when="before_merge" surface="cli" run="check retained work" negative_control="The check fails when the retained change is removed."}
Verify the change the earlier release left on the issue branch.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	facts := report.Facts{Summary: "Tested the retained change.", Verdict: "pass", Commit: head, Body: "{}"}
	receipt := submitTypedPlanReport(t, client, tester, start, facts)
	decided := readTypedPlan(t, client, r.key)
	reported := attestationAttempt(t, decided, start.Run)
	if reported.Decision != "waiting" || reported.Report == nil || reported.Report.ID != receipt.ID {
		t.Fatalf("Dispatch recorded imported tester receipt %s as %s and decided %q before it had check evidence", receipt.ID, receipt.Status, reported.Decision)
	}
	if held := typedPlanSlot(t, decided, plan.Tasks[2].ID); held.Attempt != "" || held.Ready || held.LaunchReady {
		t.Fatalf("the review slot %+v could be taken or launched while imported tester receipt %s waited for check evidence", held, receipt.ID)
	}
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]string{
		"check": "retained-proof", "verdict": "pass", "commit": head,
		"surface": "cli", "run": "check retained work", "observed": "The retained change passed the check.",
		"negative_control": "The check failed when the retained change was removed.",
	}, http.StatusCreated, nil)
	var checked dispatch.WorkflowAttempt
	var checkSets []dispatch.WorkflowCheckSet
	if !testwait.Holds(r.stepWait(), testwait.Poll, func() bool {
		view := readTypedPlan(t, client, r.key)
		checked, checkSets = attestationAttempt(t, view, start.Run), view.Checks
		return checked.Decision == "pass" && checked.CheckSerial > 0 &&
			slices.ContainsFunc(checkSets, func(set dispatch.WorkflowCheckSet) bool {
				return set.Repository == liveRepo && set.Head == head && set.Current && set.Serial == checked.CheckSerial &&
					slices.ContainsFunc(set.Checks, func(check dispatch.WorkflowCheck) bool {
						return check.ID == "retained-proof" && check.State == "yes" && check.Cursor > 0
					})
			})
	}) {
		t.Fatalf("Dispatch left imported tester receipt %s at %+v after the passing check for %s; current checks: %+v", receipt.ID, checked, head, checkSets)
	}
	tester.endTurn()
	r.resumedStep("the reviewer after the imported test passed")
	reviewer := identityOf(r.walked[1])
	snapshot := readTypedPlan(t, client, r.key)
	after := attestationAttempt(t, snapshot, start.Run)
	review := typedPlanSlot(t, snapshot, plan.Tasks[2].ID)
	if after.Decision != "pass" || after.Report == nil || after.Report.ID != receipt.ID ||
		!after.Report.ForLaunch(r.key, start.Run, start.Launch, tester.session) || !after.Report.Facts.SameAs(facts) ||
		reviewer.Run == start.Run || review.Attempt != reviewer.Run || reviewer.Phase != phase.Reviewing {
		t.Fatalf("report %s left the tester on %+v and gave the distinct reviewer task %+v for slot %+v", receipt.ID, after, reviewer, review)
	}
}

// stepStartsQuiet is how long after the walk the boot must start no step of the issue again, and give no
// agent the brief of the step the walk took again.
const stepStartsQuiet = 5 * time.Second

// briefedOnce fails when, within quiet, an agent of the issue is given the brief of the step the walk took
// again: a second delivery of the imported attempt, to the worker that took it or to another, with or
// without a new process. Other prompts stay queued for the walk.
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

// startedOnceByANewWorker reads the boot's process starts of the issue's steps (every role but the
// architect's) when the release before left the working step's worker failed at its launch limit. The import
// keeps no process for a failed claim, so the attempt starts once, by a new worker of the step's role in a new
// session; the failed claim is not launched again and no other step starts. With quiet above zero, it also
// fails on a second start within quiet of the read.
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

// resumedStep takes the first task a role gets after the boot. The task workflow sends it as the
// Dispatch task brief (renderTaskLaunchBrief), and its report identity names the attempt. The
// import made that attempt from a run of the release before, so the attempt names the run's task
// and place.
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

// wentOnFromItsStep checks that the walk went on from the step the release before left, by the worker by,
// and took no earlier step again.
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
