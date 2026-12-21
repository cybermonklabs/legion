package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var (
	deployLink2   = intake.PullRequestLink{Repo: "acme/deploy", Number: 6991}
	deployMerged2 = intake.PullRequestMerged{Repo: deployLink2.Repo, Number: deployLink2.Number, MergeSHA: "merge-6991", HeadSHA: "head-6991"}
)

// linkedAtMerge is LEGION-208 at its merge, its merger's run open (seedAt), linking links, each
// read open on fix/deploy. Where own is false the record holds no row of #42, the pull request of
// the task that merges, so that task holds no pull request of its own.
func linkedAtMerge(t *testing.T, own bool, links ...intake.PullRequestLink) (*pgxpool.Pool, func(string, intake.Fact) intake.Result, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	if !own {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
		})
	}
	apply := applyFacts(t, pool, noCheckEngine())
	mustSpend(t, "the links", apply("linked", linkEvent(t, pool, root.Key, "", 2, links...)))
	for _, link := range links {
		mustSpend(t, "the read of a link", apply("read-"+prName(link.Repo, link.Number), linkRead(root.Key, link.Repo, link.Number,
			record.PullRequestOpen, "fix/deploy")))
	}
	if pr := mergeOf(t, pool, root.Key); (pr != nil) != own {
		t.Fatalf("premise: the merge pull request of %s is %+v; want one %t", root.Key, pr, own)
	}
	return pool, apply, root
}

// reportMerger applies the merger's completion of key's merge under the fact id id, on its open run,
// and fails the test unless it is taken.
func reportMerger(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key, id string) {
	t.Helper()
	var merger record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		open, err := record.NewStore().OpenRuns(t.Context(), tx, []string{key})
		for _, run := range open {
			if run.Role == claim.RoleMerger {
				merger = run
			}
		}
		return err
	})
	if merger.Claim == "" {
		t.Fatalf("premise: %s at its merge has no open run of its merger", key)
	}
	mustTake(t, "the merger's completion "+id, apply(id, intake.HandoffComplete{Issue: key, Role: claim.RoleMerger, Claim: merger.Claim,
		Generation: storedIssue(t, pool, key).Generation, Entry: merger.Entry.Entry, Summary: "Merging the linked pull requests (" + id + ").", Commit: "head"}))
}

// The task of a run at its merge holds no pull request of its own, and its issue links pull requests
// its merger is told to merge. The merger completes first, as its role says, which finishes nothing
// while a linked one is open; the last linked merge asks the read of the task's branch (the workflow
// core's read_branch), and the merge finishes once that read finds nothing main lacks, and not
// before. The control, "its own pull request open", is today's merge: the linked merge leaves it in
// merging, and the merge of the task's own pull request takes it. The faults it catches: a linked
// merge that never finishes a merge with no pull request of its own (the take reads the task's own
// pull request alone), and a finish at the first of two linked merges.
func TestAMergeWithNoPullRequestOfItsOwnFinishesWhenItsLastLinkedPullRequestMerges(t *testing.T) {
	t.Parallel()
	t.Run("one linked pull request", func(t *testing.T) {
		t.Parallel()
		pool, apply, root := linkedAtMerge(t, false, deployLink)
		reportMerger(t, pool, apply, root.Key, "merger-report")
		stillOpen(t, pool, root.Key, phase.Merging, "the merger's completion while "+linkedPR+" is open")
		mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
		answerBranchRead(t, pool, apply, root.Key, "default", "head", "the merge of "+linkedPR)
		closedDone(t, pool, root.Key, "the merge of "+linkedPR+" and the read of the task's branch")
	})
	t.Run("two linked pull requests", func(t *testing.T) {
		t.Parallel()
		pool, apply, root := linkedAtMerge(t, false, deployLink, deployLink2)
		reportMerger(t, pool, apply, root.Key, "merger-report")
		mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
		stillOpen(t, pool, root.Key, phase.Merging, "the merge of "+linkedPR+" while acme/deploy#6991 is open")
		mustSpend(t, "the merge of acme/deploy#6991", apply("merged-6991", deployMerged2))
		answerBranchRead(t, pool, apply, root.Key, "default", "head", "the merge of acme/deploy#6991, the last linked one")
		closedDone(t, pool, root.Key, "the merge of acme/deploy#6991, the last linked one, and the read of the task's branch")
	})
	t.Run("control: its own pull request open", func(t *testing.T) {
		t.Parallel()
		pool, apply, root := linkedAtMerge(t, true, deployLink)
		reportMerger(t, pool, apply, root.Key, "merger-report")
		mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
		stillOpen(t, pool, root.Key, phase.Merging, "the merge of "+linkedPR+" while #42, the task's own, is open")
		mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		closedDone(t, pool, root.Key, "the merge of #42")
	})
}

// The task of a run at its merge holds no pull request of its own, and its issue links #6990, which
// its merger is told to merge. The merger completes, then #6990 closes without a merge. The merge
// does not finish: the issue stands in merging, the task at its merge, and once the daemon's read of
// the task branches finds none open, the architect is told pr-closed-unmerged naming #6990. The
// merger's completion sent again finishes nothing either, since a linked pull request closed without
// merging is one the architect decides. The control, "its own pull request merged first", is today's
// close of the last open pull request of the set after the task's own merged: the same close moves
// the issue into verifying and tells no close notice. The faults it catches: a close that finishes
// the merge, and a finish that reads only the open linked pull requests.
func TestAMergeWithNoPullRequestOfItsOwnWhoseLinkedPullRequestClosesUnmergedDoesNotFinish(t *testing.T) {
	t.Parallel()
	t.Run("no pull request of its own", func(t *testing.T) {
		t.Parallel()
		pool, apply, root := linkedAtMerge(t, false, deployLink)
		reportMerger(t, pool, apply, root.Key, "merger-report")
		mustSpend(t, "the close of "+linkedPR, apply("closed-6990", deployClosed))
		readBranches(t, pool, apply, root.Key)
		stillOpen(t, pool, root.Key, phase.Merging, "the close of "+linkedPR)
		told := noticesOf(t, pool, root.Key, "pr-closed-unmerged")
		if len(told) != 1 || !strings.Contains(told[0].Reason, linkedPR) {
			t.Fatalf("after the close of %s the architect holds pr-closed-unmerged %+v; want one naming it", linkedPR, told)
		}
		task := tasksOf(t, pool, noCheckEngine(), root.Key)["default"]
		if task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceMerge}) {
			t.Fatalf("after the close of %s the task is %s at %+v; want it running at its merge", linkedPR, task.State, task.Place)
		}
		reportMerger(t, pool, apply, root.Key, "merger-report-again")
		stillOpen(t, pool, root.Key, phase.Merging, "the merger's completion sent again after the close of "+linkedPR)
	})
	t.Run("control: its own pull request merged first", func(t *testing.T) {
		t.Parallel()
		pool, apply, root := linkedAtMerge(t, true, deployLink)
		mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42 while "+linkedPR+" is open")
		mustSpend(t, "the close of "+linkedPR, apply("closed-6990", deployClosed))
		readBranches(t, pool, apply, root.Key)
		closedDone(t, pool, root.Key, "the close of "+linkedPR+" after #42 merged")
		if told := noticesOf(t, pool, root.Key, "pr-closed-unmerged"); len(told) != 0 {
			t.Fatalf("the close of %s after #42 merged told pr-closed-unmerged %+v; want none: it moved the issue", linkedPR, told)
		}
	})
}

// The task of a run at its merge holds no pull request of its own, and its issue links #6990, which
// its merger is told to merge. #6990 then merges into legion/LEGION-300, the branch of another
// issue's pull request, which is no merge of the issue: its change reaches main only through that
// branch's merge. The merge does not finish, whether the merger completed before that merge or
// after it: the issue stands in merging, the task at its merge, and the architect is told
// pr-merged-into-base naming #6990. The control, "merged onto main", is the same merge onto main,
// the issue's merge, which finishes it. The faults it catches: a linked merge that finishes the
// merge whatever base it merged into, and a merger's completion that finishes it after such a
// merge (the link read as holding nothing, merged).
func TestAMergeWithNoPullRequestOfItsOwnWhoseLinkedPullRequestMergesIntoAnotherIssuesBranchDoesNotFinish(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		base          string
		reportedFirst bool
	}{
		{name: "merger completed first", base: "legion/LEGION-300", reportedFirst: true},
		{name: "merger completes after", base: "legion/LEGION-300"},
		{name: "control: merged onto main", base: "main", reportedFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply, root := linkedAtMerge(t, false, deployLink)
			seedIssue(t, pool, record.Issue{Key: "LEGION-300", Repo: "acme/deploy", GitHubRepo: "acme/deploy", DefaultBranch: "main",
				Tree: "LEGION-300", Project: "LEGION", Title: "other", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				Rank: "W", LastDispatchSeq: 1})
			seedPR(t, pool, record.PullRequest{Issue: "LEGION-300", Repo: "acme/deploy", Number: 7000, Branch: tc.base, Base: "main",
				HeadSHA: "head-7000", State: record.PullRequestOpen})
			if tc.reportedFirst {
				reportMerger(t, pool, apply, root.Key, "merger-report")
			}
			merged := deployMerged
			merged.Base, merged.MergedAt = tc.base, linkedAt.Add(time.Hour)
			mustSpend(t, "the merge of "+linkedPR+" into "+tc.base, apply("merged-6990", merged))
			if tc.base == "main" {
				answerBranchRead(t, pool, apply, root.Key, "default", "head", "the merge of "+linkedPR+" onto main")
				closedDone(t, pool, root.Key, "the merge of "+linkedPR+" onto main and the read of the task's branch")
				return
			}
			if pr := storedPullRequest(t, pool, "acme/deploy", 6990); pr == nil || !pr.MergedIntoIssueBase {
				t.Fatalf("premise: %s is %+v; want it merged into another issue's branch", linkedPR, pr)
			}
			if !tc.reportedFirst {
				reportMerger(t, pool, apply, root.Key, "merger-report")
			}
			stillOpen(t, pool, root.Key, phase.Merging, "the merge of "+linkedPR+" into "+tc.base)
			task := tasksOf(t, pool, noCheckEngine(), root.Key)["default"]
			if task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceMerge}) {
				t.Fatalf("after the merge of %s into %s the task is %s at %+v; want it running at its merge", linkedPR, tc.base, task.State, task.Place)
			}
			told := noticesOf(t, pool, root.Key, record.PRMergedIntoBaseNotice)
			if len(told) != 1 || !strings.Contains(told[0].Reason, linkedPR) || told[0].Role != claim.RoleArchitect {
				t.Fatalf("after the merge of %s into %s the architect holds %s %+v; want one naming it", linkedPR, tc.base, record.PRMergedIntoBaseNotice, told)
			}
		})
	}
}
