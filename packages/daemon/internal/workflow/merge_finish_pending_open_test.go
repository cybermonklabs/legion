package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A implements; M, the task that merges, needs A and its one step is the planner's. A person merges
// A's pull request into main, so M's join leaves M's branch holding nothing main lacks and the outbox
// opens no pull request of M (daemon/outbox_task_branch.go's openTaskPullRequest; M's row is deleted
// as the state it leaves). M's planner passes at no commit, which is M's last step, and M reaches its
// merge, its merger started. Then a commit lands on M's branch and GitHub's push of it is
// applied, which asks the outbox to open M's pull request (a task_branch row that asks the open,
// record.TaskBranch.OpenPullRequest: queueTaskPullRequestOpen), and M's merger reports before that
// row runs. M's branch may hold work main lacks that no pull request holds yet, so the report does
// not finish M's merge: the issue stands in merging, M runs at its merge, and the row that asks the
// open is still queued, so its run finds M at its merge and opens the pull request M's merger then
// merges.
//
// The fault it catches is a report that finishes the merge of a task whose branch took a commit
// after its join and before the open of its pull request ran: M done at its merge and the issue in
// verifying, so the queued open finds M done and finishes without acting
// (daemon's openTaskPullRequestAfterJoin), and the commit reaches main in no pull request.
func TestAMergerReportWhileTheOpenOfItsTasksPullRequestIsQueuedKeepsTheTaskMerging(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"planner"}, agents: []claim.Agent{"planner-m"}, needs: []string{"a"}, state: record.TaskWaiting})
	key, ownM, pullA := f.issue.Key, f.pulls["m"], f.pulls["a"]
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := record.NewStore().DeletePullRequest(t.Context(), tx, ownM.Repo, ownM.Number); err != nil {
			return err
		}
		return record.NewStore().SetJoinedHeads(t.Context(), tx, key, f.issue.Generation, "m", "", nil)
	})
	apply := applyFactsRaw(t, f.pool, f.engine)
	merge := record.TaskPlace{Kind: record.PlaceMerge}

	mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
	mustTake(t, "a person's merge of A's pull request into main", apply("merged-a", intake.PullRequestMerged{
		Repo: pullA.Repo, Number: pullA.Number, HeadSHA: "head-a", MergeSHA: "merge-a", Base: "main", MergedAt: stepClock.Add(time.Hour)}))
	joinsEndAll(t, f.pool, f.engine)
	deliverStart(t, f.pool, key, "m", claim.RolePlanner)
	planned := completedBy(t, key, claim.RolePlanner, "planner-m", "m", "")
	planned.Commit, planned.HandoffRecord = "", "m-plan"
	planned.Entry = taskRoleRun(t, f.pool, f.engine, key, "m", claim.RolePlanner).Entry.Entry
	if result, err := completionAnswered(t, f, "m-plan", planned); err != nil || result.Refusal != nil || result.Unspent {
		t.Fatalf("setup: M's planner's report at no commit: error %v, refusal %+v, unspent %t; want it taken", err, result.Refusal, result.Unspent)
	}
	m := tasksOf(t, f.pool, f.engine, key)["m"]
	if at := issueAt(t, f.pool, key); at != phase.Merging || m.State != record.TaskRunning || m.Place != merge ||
		len(startsOfTask(t, f.pool, key, claim.RoleMerger, "m")) != 1 {
		t.Fatalf("setup: the issue stands in %s and M is %s at %+v, wait %q, with %d merger starts; want merging, M running at its merge, one merger start",
			at, m.State, m.Place, m.StepWait, len(startsOfTask(t, f.pool, key, claim.RoleMerger, "m")))
	}
	deliverStart(t, f.pool, key, "m", claim.RoleMerger)

	mustTake(t, "GitHub's push of cleanup-m onto M's branch", apply("cleanup-push", intake.Push{
		Repo: ownM.Repo, Branch: m.BranchOf(key), Before: m.JoinedHead, After: "cleanup-m",
		Pusher: "legion-implement[bot]", Sender: "legion-implement[bot]"}))
	if opens := taskPullOpensOf(t, f.pool, key); len(opens) != 1 || opens[0].Task != "m" {
		t.Fatalf("premise: after the push the outbox holds the opens %+v; want one, of M", opens)
	}
	if own := censusOwnPull(t, f, "m"); own != nil {
		t.Fatalf("premise: M already holds its own pull request %+v; want none", own)
	}

	run := taskRoleRun(t, f.pool, f.engine, key, "m", claim.RoleMerger)
	report := completedBy(t, key, claim.RoleMerger, "merger", "m", "")
	report.Claim, report.Entry, report.HandoffRecord = run.Claim, run.Entry.Entry, "merger-report"
	reported := apply("merger-report", report)
	if reported.Refusal != nil || reported.Unspent {
		t.Fatalf("the merger's report = %+v (refusal %+v); want it taken", reported, reported.Refusal)
	}
	m = tasksOf(t, f.pool, f.engine, key)["m"]
	if at := issueAt(t, f.pool, key); at != phase.Merging || m.State != record.TaskRunning || m.Place != merge {
		t.Fatalf("after the merger's report, with the open of the pull request of M's pushed commit still queued, the issue stands in %s and M is %s at %+v; "+
			"want merging, M running at its merge, so the queued open finds M there", at, m.State, m.Place)
	}
	if opens := taskPullOpensOf(t, f.pool, key); len(opens) != 1 || opens[0].Task != "m" {
		t.Fatalf("after the merger's report the outbox holds the opens %+v; want M's still queued", opens)
	}
}
