// The whole-daemon tests of issues of one task that the release before this slice left mid-walk
// (check p9-one-task-release; copies Task 14 and engine Task 16 of part P9's row 7), on the rig of
// an issue the release before left (leftIssueRig, tasks_release_rig_test.go).
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// defaultStepsAtTesting is an issue of one task, the project's default steps `implementer tester
// reviewer` as the task default, that the release before left at its tester's step.
var defaultStepsAtTesting = leftIssue{source: record.PlanSourceDefault, task: stepplan.DefaultTask,
	steps: []string{"implementer", "tester", "reviewer"}, place: 2}

// Check p9-one-task-release, its first test. An issue of one task that the release before task
// copies left at testing keeps the working copy of the issue: its tester, resumed, tests there, and
// the task of its reviewer, as this release composes it (composedTask) and as the walk is given it,
// names legion/<KEY> and the issue's own working copy, which every role is given (issuesCopy). No
// name is given in plan_branches: it holds the one row the upgrade wrote, the issue's branch given
// as to a plan of one task, and no other. No task_branch row is queued after the upgrade (queued),
// and no task names a `legion working-copy` (onTheIssuesCopy, which also holds each step's task to the issue's
// working copy and finds no working copy of a task in the pod). The issue then goes on to done.
//
// Its control (the check's first): record.PlanTask.BranchOf answers legion/<KEY>.default for a task
// row that holds no branch, its `return claim.IssueBranch(issueKey)` read as
// `return claim.TaskBranch(issueKey, "default")`. The test fails on the task of the reviewer,
// which then names that branch.
func TestAnIssueThatRunsAtTheReleaseKeepsItsWorkingCopy(t *testing.T) {
	t.Parallel()
	r := newLeftIssueRig(t, defaultStepsAtTesting)
	tester, test := r.nextStep("the tester's step that " + r.key + " stood at")
	if test.phase != string(phase.Testing) || test.place != 2 || tester.token != r.token(claim.RoleTester) {
		t.Fatalf("the first step %s was given after the boot is %s step %d by %s, want its tester's step 2, which the release before left it at",
			r.key, test.phase, test.place, tester.token)
	}
	r.workStep(tester, test)

	composed := r.composedTask(claim.RoleReviewer, 3)
	want := toldCopy{branch: claim.IssueBranch(r.key), dir: r.issueDir()}
	if told, ok := taskStepOf(shimwire.Prompt{Message: composed}); !ok || told.copy() != want {
		t.Fatalf("the task this release composed for the reviewer of %s names the working copy %s in %s, want the issue's own, %s in %s. Its task: %q",
			r.key, told.branch, told.dir, want.branch, want.dir, composed)
	}
	reviewer, review := r.nextStep("the reviewer's step of " + r.key)
	agent, _ := reviewer.token.Slot()
	review.agent = agent
	if want = r.issuesCopy(agent); review.phase != string(phase.Reviewing) || review.copy() != want {
		t.Fatalf("the reviewer %s of %s was given %s step %d on %s in %s, want its review on the issue's own %s in %s",
			reviewer.token, r.key, review.phase, review.place, review.branch, review.dir, want.branch, want.dir)
	}
	r.workStep(reviewer, review)
	r.walkOn(nil)

	if given, want := r.branchesGiven(), []string{claim.IssueBranch(r.key) + " one task"}; !slices.Equal(given, want) {
		t.Fatalf("plan_branches holds %v for %s, want %v alone, the issue's branch the upgrade gave as to a plan of one task: no name is given", given, r.key, want)
	}
	if queued := r.queued(); slices.Contains(queued, string(record.OutboxKindTaskBranch)) {
		t.Fatalf("the outbox queued the rows %v for %s after the upgrade, want no task_branch row", queued, r.key)
	}
	r.onTheIssuesCopy()
}

// Check p9-one-task-release, its second test. Issues of one task that the release before left at
// each step of `implementer reviewer`, and one that it held at testing for a failed claim of its
// tester, each go on from that step to done (wentOnFromItsStep): the first step the walk takes
// after the boot is the one the issue stood at, by that step's role, and no step of an earlier place
// is taken. The claims the boot resumes keep the sessions the release before recorded
// (resumedInItsSession). The held issue goes on once its owner retries it (retryHeld).
//
// Its control (the check's second): the boot starts each issue of one task that the release before
// left at a step again at its first step. In workflow's booted (internal/workflow/resume.go), after
// the status repair, each issue whose plan holds one task standing at a step past its first is
// moved back to step 1 and started there (a plant). The subtest of the issue left at its step 2
// then fails, because the issue starts again at its first step, the implementer's.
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
			if tc.left.held {
				r.retryHeld()
			} else {
				r.meet(tc.left.role())
				r.resumedInItsSession(tc.left.role())
			}
			r.walkOn(nil)
			r.wentOnFromItsStep()
		})
	}
}

// composedTask waits for the latest run of role's step at the left task's place, at the issue's
// generation, to hold the task this release composed for that step's start (record.RunEntry.Task,
// step_starts.entry_task), which the claim's delivery keeps and sends, and answers it.
func (r *leftIssueRig) composedTask(role claim.Role, place int) string {
	r.t.Helper()
	var task string
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		err := r.st.Pool().QueryRow(context.Background(), `select entry_task from step_starts where issue = $1
			and generation = (select generation from issues where key = $1) and task = $2 and kind = $3 and place = $4
			and role = $5 order by starts desc limit 1`, r.key, r.left.task, record.PlaceStep, place, string(role)).Scan(&task)
		return err == nil && task != ""
	}) {
		r.t.Fatalf("within %s the store held no task of the %s's step %d of task %s of %s", stepRecordsWait, role, place, r.left.task, r.key)
	}
	return task
}

// branchesGiven is each name plan_branches holds as given for the issue, `<branch>` and ` one task`
// where it was given as to a plan of one task, in branch order.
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

// retryHeld is the owner of the held issue retrying it, as its architect retries an issue held for
// a failed claim (retry_or_escalate, `POST /legion/v1/phase/retry` with the decision retry and no
// task named), in a turn of its own.
func (r *leftIssueRig) retryHeld() {
	r.t.Helper()
	architect := r.meet(claim.RoleArchitect)
	architect.ownTurn()
	status, body := r.d.request(http.MethodPost, "/legion/v1/phase/retry", api.PhaseRetryRequest{GrantID: architect.grant(), Issue: r.key,
		Decision: intake.RetryDecision, Reason: "the tester's launches failed before the release; try it again"}, false)
	if status != http.StatusOK {
		r.t.Fatalf("the owner's retry of %s, held at %s = %d %s, want 200", r.key, r.left.stands(), status, body)
	}
}

// wentOnFromItsStep fails the test unless the issue went on from the step the release before left
// it at: the first step of its task the walk took after the boot is that step, at its place, taken
// by the claim of its role; no step at an earlier place was taken. Its caller's walkOn(nil) has
// already driven the issue to done.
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
