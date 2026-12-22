// The whole-daemon tests of a task that implements nothing and needs no task, such as the owner's
// acceptance alone: it ends with no pull request and does not merge, and a task that needs it
// starts after its pass and joins nothing of it. Each test boots the daemon over the real Dispatch
// of this package's tests, and the issue's owner gives the plan through register_plan.
package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The plan `acceptance:owner` alone is taken, and its owner's sign-off finishes the issue with no
// pull request: the issue waits in verifying for the checks of its goal,
// with no merger started, no retro started, no pull request in the record and no production check
// opened although the project runs one (`production_check: tester`); its close on its checks then
// puts it at done. The words of its close-waits notice are workflow's
// TestTheCloseWaitsWordsOfAnIssueWithNoMergeSayNoPullRequestMerged. The fault it catches on the
// release before is the refusal of the plan at register_plan; past it, a task that merges with
// nothing to merge (a merger and a retro started on no pull request) and a close that waits for
// ever for the production check of a merge never made.
func TestRegisteredAcceptanceOnlyPlanFinishesWithoutAPullRequest(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1,
		config.Project{ProductionCheck: claim.RoleTester})
	r.givePlan("acceptance:owner")
	r.openGate(phase.Accepting)
	r.assertNoWorkTaskHasNoBranch("a")
	if into := r.signOff(r.key); into != phase.Verifying && into != phase.Done {
		t.Fatalf("the owner's sign-off of %s moved it into %s, want verifying or done", r.key, into)
	}
	r.waitPhase(phase.Done)

	if launches := r.launchesOfRole(claim.RoleMerger); len(launches) != 0 {
		t.Errorf("%s's merger was launched %v, want no merger for a plan with no pull request", r.key, launches)
	}
	if starts := r.stepStarts(); slices.ContainsFunc(starts, func(start string) bool {
		return strings.Contains(start, " retro ") || strings.Contains(start, " merge ")
	}) {
		t.Errorf("%s's step starts are %v, want its acceptance alone: no retro and no merge", r.key, starts)
	}
	var pulls int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from pull_requests where issue = $1`, r.key).Scan(&pulls); err != nil {
		t.Fatal(err)
	}
	if pulls != 0 {
		t.Errorf("%s's record holds %d pull requests, want none", r.key, pulls)
	}
	if r.checkOpened() {
		t.Errorf("%s has a production check, want none: it made no merge", r.key)
	}
	issue := recordOf(t, r.st.Pool(), r.records, r.key)
	if issue.Merge.Merged() || issue.ClosedOnChecksAt == nil {
		t.Errorf("%s closed with the merge %+v, closed on its checks at %v; want no merge and a close on its checks", r.key, issue.Merge, issue.ClosedOnChecksAt)
	}
}

// Both independent tasks end at sign-off. With no merging task to own the wait, the issue
// itself must still close on its checks after both are done.
func TestIndependentNoWorkTasksCloseOnTheIssuesChecks(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{
		order: []string{"a", "b"},
		steps: map[string]string{"a": "acceptance:owner", "b": "acceptance:owner"},
	})
	r.openGate(phase.Accepting)
	r.assertNoWorkTaskHasNoBranch("a")
	r.assertNoWorkTaskHasNoBranch("b")
	r.signOffMergeTask("a", 1, 1)
	if got := r.d.state().Issues[r.key].Phase; got != phase.Accepting {
		t.Fatalf("%s after signing off a is in %s, want accepting while b waits for sign-off", r.key, got)
	}
	r.signOffMergeTask("b", 1, 1)
	r.waitPhase(phase.Done)
	issue := recordOf(t, r.st.Pool(), r.records, r.key)
	if issue.Merge.Merged() || issue.ClosedOnChecksAt == nil {
		t.Fatalf("%s closed with the merge %+v, closed on its checks at %v; want no merge and a close on its checks", r.key, issue.Merge, issue.ClosedOnChecksAt)
	}
}

// noWorkNeeded is a plan whose task b, which implements, needs task a, the owner's acceptance
// alone: a has no work, so b, the task no task needs, is the one that merges.
var noWorkNeeded = tasksPlan{order: []string{"a", "b"}, needs: map[string][]string{"a": nil, "b": {"a"}},
	steps: map[string]string{"a": "acceptance:owner", "b": "implementer reviewer"}}

// A task that needs a task with no work starts after that task's pass and joins nothing of it: b
// waits while a stands at its owner's acceptance, and its first step starts once the owner signed
// a off and runs, on a branch whose join holds no input of a. No pull request is opened from a's
// branch. The walk stops once b's first step ran: the merge of b's pull request is the example
// plan's walk, which other tests hold. The fault it catches on the release before is the refusal
// of a at register_plan; past it, a join that waits for ever for a head of a, which has none
// (record.StoredPlan.JoinInputs and JoinOf, the workflow core's joinInputs).
func TestATaskThatNeedsANoWorkTaskStartsAfterItsPassAndJoinsNothing(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(noWorkNeeded)
	r.openGate(phase.Accepting)
	r.assertNoWorkTaskHasNoBranch("a")
	if states := r.taskStates(); states["b"] == record.TaskRunning {
		t.Fatalf("b runs before a's sign-off, its tasks %v: want it waiting for a", states)
	}
	if into := r.signOff(r.key); into != phase.Implementing {
		t.Fatalf("the owner's sign-off of a moved %s into %s, want implementing, b's first step", r.key, into)
	}
	r.walkOn(func() bool { _, ran := r.firstRunning["b"]; return ran })

	r.startedAfter("b", "a")
	if branch := claim.TaskBranch(r.key, "a"); r.openPullOf(branch) != 0 {
		t.Errorf("a pull request is open on %s, a's branch, want none: a has no work", branch)
	}
	// The end of b's join writes its joined head (the base head where it merged nothing in): the
	// join's inputs are read once it is written, so the check is not of a join not yet made.
	var joinedHead string
	var branch string
	var joinAttempt int
	var joined []string
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		if err := r.st.Pool().QueryRow(t.Context(), `select coalesce(joined_head, ''),
			coalesce(array(select jsonb_object_keys(joined_inputs)), '{}'), branch, join_attempt from plan_tasks
			where issue = $1 and task = 'b' and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key).
			Scan(&joinedHead, &joined, &branch, &joinAttempt); err != nil {
			t.Fatal(err)
		}
		return joinedHead != ""
	}) {
		t.Fatalf("b's join wrote no joined head within %s", stepRecordsWait)
	}
	if want := claim.TaskBranch(r.key, "b"); branch != want || joinAttempt == 0 {
		t.Errorf("work task b has branch %q and join attempt %d, want %q and a completed join", branch, joinAttempt, want)
	}
	if slices.Contains(joined, "a") {
		t.Errorf("b's join holds the inputs %v, want no input of a", joined)
	}
}

// S25: an architect's integration parent whose plan is `acceptance:owner` alone, with a child of
// its tree whose own pull request merges into main. The child's merge closes the child on its
// checks, and the parent's sign-off then finishes the parent with no pull request of its own: it
// waits in verifying while anything beneath it is open, starts no merger, and closes on its checks.
// The project runs no production check, so the child's close reads the checks of its goal alone
// (the first test of this file holds the parent's close with a production check on).
// The fault it catches on the release before is the refusal of the parent's plan at register_plan;
// past it, a parent that merges with nothing to merge, or whose close waits for ever for a pull
// request it never made.
func TestAChildsMergeIntoAnAcceptanceOnlyParentClosesTheChildAndTheParentFinishesWithNoPullRequest(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	parent := r.key
	r.givePlan("acceptance:owner")
	r.openGate(phase.Accepting)
	r.assertNoWorkTaskHasNoBranch("a")

	number := r.number + 1
	child := r.seedChildAtMerging(number, "A child whose work the parent integrates")
	r.github.open(claim.IssueBranch(child), number)
	r.github.merged(number)
	r.publishMergeOf(number, child, stepRecordsHead, "main")
	r.waitPhaseOf(child, phase.Done)

	if into := r.signOff(parent); into != phase.Verifying && into != phase.Done {
		t.Fatalf("the owner's sign-off of %s moved it into %s, want verifying or done", parent, into)
	}
	r.waitPhaseOf(parent, phase.Done)
	if launches := r.launchesOfRole(claim.RoleMerger); len(launches) != 0 {
		t.Errorf("%s's merger was launched %v, want none", parent, launches)
	}
	var pulls int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from pull_requests where issue = $1`, parent).Scan(&pulls); err != nil {
		t.Fatal(err)
	}
	if pulls != 0 {
		t.Errorf("%s's record holds %d pull requests, want none", parent, pulls)
	}
	if got := recordOf(t, r.st.Pool(), r.records, child); got.ClosedOnChecksAt == nil || !got.Merge.Merged() {
		t.Errorf("%s closed with the merge %+v, closed on its checks at %v; want its own merge and a close on its checks", child, got.Merge, got.ClosedOnChecksAt)
	}
	if got := recordOf(t, r.st.Pool(), r.records, parent); got.ClosedOnChecksAt == nil || got.Merge.Merged() {
		t.Errorf("%s closed with the merge %+v, closed on its checks at %v; want no merge and a close on its checks", parent, got.Merge, got.ClosedOnChecksAt)
	}
}

// assertNoWorkTaskHasNoBranch checks the persisted branch allocation and join attempt.
// A completed join cannot hide a setup the task should never have owed.
func (r *ownerStepsRig) assertNoWorkTaskHasNoBranch(task string) {
	t := r.t
	t.Helper()
	var branch string
	var attempt int
	if err := r.st.Pool().QueryRow(t.Context(), `select branch, join_attempt from plan_tasks
		where issue = $1 and task = $2 and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key, task).
		Scan(&branch, &attempt); err != nil {
		t.Fatal(err)
	}
	if branch != "" || attempt != 0 {
		t.Fatalf("no-work task %s has branch %q and join attempt %d, want no branch and no join", task, branch, attempt)
	}
}

// seedChildAtMerging records a child of the walk's root titled title, created in Dispatch and held
// by the daemon's store at merging at generation 1, a run with no plan rows, on open pull request
// number at stepRecordsHead into main. It answers the child's key.
func (r *ownerStepsRig) seedChildAtMerging(number int, title string) string {
	t := r.t
	t.Helper()
	var created createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title}, http.StatusCreated, &created)
	parent := r.key
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: created.Key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Parent: &parent, Project: r.cfg.Project,
			Title: title, Phase: phase.Merging, Generation: 1, Status: "retro", DispatchStatus: "retro",
			Rank: created.Rank, LastDispatchSeq: created.LastSeq, HandedOver: true,
		}, phase.Merging); err != nil {
			return err
		}
		return r.records.PutPullRequest(ctx, tx, stepRecordsPullRequest(created.Key, number))
	}); err != nil {
		t.Fatalf("seed %s: %v", created.Key, err)
	}
	return created.Key
}
