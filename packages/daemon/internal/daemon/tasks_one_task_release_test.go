package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
			r := newLeftIssueRig(t, tc.left)
			r.meet(claim.RoleArchitect)
			r.resumedInItsSession(claim.RoleArchitect)
			r.meet(tc.left.role())
			r.resumedInItsSession(tc.left.role())
			_, step := r.nextStep("the first resumed step of " + r.key)
			if tc.left.role() == claim.RoleReviewer &&
				(strings.Contains(step.text, "Assigned pull request:") || strings.Contains(step.text, "#0")) {
				t.Fatalf("the review run of %s recorded no pull request, but its resumed brief names one: %q", r.key, step.text)
			}
			r.wentOnFromItsStep()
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
	restore := func() (*supervision, *fake.Runtime, []claim.Token) {
		t.Helper()
		sup, rt := newOutboxSupervisor(t, r.project, t.TempDir())
		onTheClaimsStore(sup, r.st, false)
		sup.deps.TaskClaim = r.st.HasTaskClaim
		unfinished, err := sup.restore(ctx, []supervise.Claim{readClaim()})
		if err != nil {
			t.Fatalf("restore the tester: %v", err)
		}
		boot := &supervision{log: sup.log, supervisor: sup, runtime: rt, refreshGate: sup.deps.RefreshGate}
		return boot, rt, unfinished
	}

	first, firstRuntime, unfinished := restore()
	if len(unfinished) != 0 {
		t.Fatalf("the failed tester was already among unfinished launches %v", unfinished)
	}
	m, ok := first.supervisor.Machine(token)
	if !ok {
		t.Fatalf("the first boot restored no tester machine for %s", token)
	}
	if requeued, err := m.ResumeImportedFailedTaskClaim(ctx, 1, func(ctx context.Context) (bool, error) {
		return r.st.ImportedLaunchOfAFailedClaim(ctx, launches[0])
	}); err != nil || !requeued {
		t.Fatalf("requeue the imported tester: requeued %t, error %v", requeued, err)
	}
	first.supervisor.stop()
	if launched := launchesOf(firstRuntime, token); len(launched) != 0 {
		t.Fatalf("the first daemon made %d launches before the restart, want none", len(launched))
	}

	second, secondRuntime, unfinished := restore()
	if !slices.Equal(unfinished, []claim.Token{token}) {
		t.Fatalf("the second boot restored unfinished launches %v, want tester %s alone", unfinished, token)
	}
	if refused := second.launchUnfinished(ctx, waitingLaunches(unfinished)); len(refused) != 0 {
		t.Fatalf("the second boot refused %v", refused)
	}
	made := launchesOf(secondRuntime, token)
	wantFile := sessionFile(r.sessions[claim.RoleTester])
	if len(made) != 1 || made[0].Method != "Resume" || made[0].Spec.Generation != 2 || made[0].Spec.ResumeSessionFile != wantFile {
		t.Fatalf("the second boot made %+v, want one resume of %s at generation 2", made, wantFile)
	}
	second.supervisor.stop()
	if c := readClaim(); c.Locator == nil || c.BootRelaunchOwed || c.KeptSessionResume != 0 {
		t.Fatalf("the second boot left process %v, relaunch owed %t and resume generation %d", c.Locator, c.BootRelaunchOwed, c.KeptSessionResume)
	}
	third, thirdRuntime, unfinished := restore()
	if len(unfinished) != 0 {
		t.Fatalf("the third boot restored unfinished launches %v after the resume", unfinished)
	}
	third.launchUnfinished(ctx, waitingLaunches(unfinished))
	if launched := launchesOf(thirdRuntime, token); len(launched) != 0 {
		t.Fatalf("the third boot made %d duplicate launches", len(launched))
	}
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
	if first := r.walked[0]; first.task != left.task || first.phase != string(left.stands()) || first.place != left.place || first.token != r.token(left.role()) {
		r.t.Fatalf("%s, left at its step %d (%s) by the release before, went on from %s step %d of task %s by %s: want from its step %d. The steps taken: %v",
			r.key, left.place, left.stands(), first.phase, first.place, first.task, first.token, left.place, taken)
	}
	for _, step := range r.walked {
		if step.place != 0 && step.place < left.place {
			r.t.Fatalf("%s, left at its step %d by the release before, started again at its step %d (%s): want it to go on from its step %d. The steps taken: %v",
				r.key, left.place, step.place, step.phase, left.place, taken)
		}
	}
}
