package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// ACME-0's plan: z, the task that merges, on legion/ACME-0, needs b on legion/ACME-0.b. b is done
// and z stands at its merge place, so z's join took b before anything below. Only then does
// ACME-1, a child of ACME-0, merge #43 into legion/ACME-0.b and close: its change is on b's branch
// after z's join, so z's branch does not hold it, and z's #45, at head-45, merging legion/ACME-0
// into main carries nothing of it. #45's merge asks GitHub whether head-45 holds merge-43
// (readStackedCarry), the compare answers diverged (answerCarryReads, nothing held), and no
// production check of ACME-1 opens on #45: its architect is told once that #45's merge is not shown
// to hold the change (tellUnshownCarry), and its wait stands on b's branch. b's #46 then merges
// legion/ACME-0.b into main and carries the wait: the check opens on #46. The control: the same
// child merged into z's own branch legion/ACME-0, which #45's merge carries with no read, opens its
// check on #45.
//
// The faults it catches are the merge of the task that merges carrying a wait on a needed task's
// branch whose change it does not hold, and a wait spent at that merge, which leaves #46's merge
// nothing to carry.
func TestAChildMergedIntoANeededBranchAfterTheJoinIsNotCarried(t *testing.T) {
	t.Parallel()
	const root, child, repo, task = "ACME-0", "ACME-1", "acme/widgets", "legion/ACME-0.b"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		base  string
		opens bool
	}{
		{"into_a_needed_branch_after_the_join", task, false},
		{"control_into_legion_ACME-0", claim.IssueBranch(root), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply := stackedJoinTree(t,
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-b"}, state: record.TaskDone},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: []string{"b"},
					state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
			for id, branch := range map[string]string{"b": task, "z": claim.IssueBranch(root)} {
				seedTaskBranch(t, pool, root, id, branch)
			}
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: claim.IssueBranch(root), Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: tc.base, HeadSHA: "head", State: record.PullRequestOpen})
			mergeChildAndClose(t, pool, apply, tc.base, childAt)
			told := len(noticesOf(t, pool, child, record.PRMergedIntoBaseNotice))
			apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: childAt.Add(2 * time.Minute)})
			reads := answerCarryReads(t, pool, apply, child, nil, "")
			check := productionCheck(t, pool, child)
			if tc.opens {
				if len(reads) != 0 || check == nil || !check.Open() || check.Number != 45 {
					t.Errorf("after #45 merged into main, %s's reads = %+v and production check = %+v, want no read and the check open on #45: #45 merged the branch the check waited for",
						child, reads, check)
				}
				return
			}
			if want := []carryRead{{issue: child, base: task, commit: "merge-43", head: "head-45"}}; !slices.Equal(reads, want) {
				t.Errorf("the stacked carry reads after #45 merged into main = %+v, want %+v", reads, want)
			}
			assertNotShown(t, pool, child, 43, task, childAt, told, check)
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 46, Branch: task, Base: "main", HeadSHA: "head-46", State: record.PullRequestOpen})
			apply("task-merged-into-main", intake.PullRequestMerged{Repo: repo, Number: 46, HeadSHA: "head-46", MergeSHA: "merge-46", Base: "main", MergedAt: childAt.Add(3 * time.Minute)})
			if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.Number != 46 {
				t.Errorf("production check of %s after #46 merged %s into main = %+v, want open on #46", child, task, check)
			}
		})
	}
}

// A stacked carry read decides a wait on a branch of another task of the issue by GitHub's compare
// alone, whatever the plan records of that task (readStackedCarry, stackedCarryRead; LEGION
// 2026-12-21 00:27Z), and the merge of the task that merges opens no check it is not shown to
// carry. ACME-0's plan holds z, the task that merges, on legion/ACME-0, which needs b on
// legion/ACME-0.b, which needs c on legion/ACME-0.c; ACME-1, a child of ACME-0, merges #43 into a
// branch of that plan and closes, and z's #45, at head-45, merges into main. Each case:
//   - transitive_need: #43 into c's branch after z's join, which z records no head of; head-45
//     does not hold merge-43 (diverged): no check, the wait stands, one notice.
//   - legacy_plan: the plan records no task attestations (record.StoredPlan.TaskAttestations), so
//     no passed or joined head of b; #43 into b's branch before z's join, so head-45 holds
//     merge-43 (ahead): the check opens on #45.
//   - squash_merge: as legacy_plan, but GitHub squashed #45 into main, so its merge commit
//     squash-45 descends from no commit of z's branch and holds merge-43 by no ancestry; head-45
//     does (ahead), and the squash put head-45's tree on main: the check opens on #45.
//   - failed_read: #43 into b's branch, and the read of GitHub fails at its last attempt: no
//     check, the wait stands, one notice that names the failure.
//   - no_merge_commit: #43's merge into b's branch is recorded with no merge commit, so there is
//     nothing to compare: no read, no check, the wait stands, one notice.
//   - no_merge_commit_beside_an_earlier_merge: the same, with ACME-3's #47 merged into b's branch a
//     minute before at merge-47, which head-45 holds: #47's commit need not hold #43's change, so
//     it is not compared in its place.
//
// The faults it catches are a wait on another task's branch carried unread, a check opened on a
// merge whose head does not hold the change, and an answer that tells the architect nothing.
func TestAStackedCarryReadDecidesAWaitOnAnotherTasksBranch(t *testing.T) {
	t.Parallel()
	const root, child, repo = "ACME-0", "ACME-1", "acme/widgets"
	const needed, transitive = "legion/ACME-0.b", "legion/ACME-0.c"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		base     string
		mergeSHA string
		// squash is a merge of #45 that GitHub squashed: its merge commit descends from no
		// commit of z's branch.
		squash bool
		holds  map[string][]string
		failed string
		read   bool
		opens  bool
		// earlier seeds ACME-3's #47 merged into base a minute before #43, at merge-47.
		earlier bool
	}{
		{name: "transitive_need", base: transitive, mergeSHA: "merge-43", read: true},
		{name: "legacy_plan", base: needed, mergeSHA: "merge-43", holds: map[string][]string{"head-45": {"merge-43"}}, read: true, opens: true},
		{name: "squash_merge", base: needed, mergeSHA: "merge-43", squash: true, holds: map[string][]string{"head-45": {"merge-43"}, "squash-45": {}}, read: true, opens: true},
		{name: "failed_read", base: needed, mergeSHA: "merge-43", holds: map[string][]string{"head-45": {"merge-43"}}, failed: "502 Bad Gateway", read: true},
		{name: "no_merge_commit", base: needed},
		{name: "no_merge_commit_beside_an_earlier_merge", base: needed, holds: map[string][]string{"head-45": {"merge-47"}}, earlier: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply := stackedJoinTree(t,
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-c"}, state: record.TaskDone},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-b"}, needs: []string{"c"}, state: record.TaskDone},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: []string{"b"},
					state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
			for id, branch := range map[string]string{"c": transitive, "b": needed, "z": claim.IssueBranch(root)} {
				seedTaskBranch(t, pool, root, id, branch)
			}
			if attested := planAttests(t, pool, root); attested {
				t.Fatalf("premise: the plan of %s records task attestations, want a plan that records none", root)
			}
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: claim.IssueBranch(root), Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: tc.base, HeadSHA: "head", State: record.PullRequestOpen})
			if tc.earlier {
				seedAt(t, pool, record.Issue{Key: "ACME-3", Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
					DefaultBranch: "main", Title: "sibling", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "C"}, phase.Merging)
				seedPR(t, pool, record.PullRequest{Issue: "ACME-3", Repo: repo, Number: 47, Branch: "legion/ACME-3", Base: tc.base, HeadSHA: "head-47",
					State: record.PullRequestMerged, MergeSHA: "merge-47", MergedAt: childAt.Add(-time.Minute), MergedIntoIssueBase: true})
			}
			mergeChildAtAndClose(t, pool, apply, tc.base, tc.mergeSHA, childAt)
			told := len(noticesOf(t, pool, child, record.PRMergedIntoBaseNotice))
			merged := intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: childAt.Add(2 * time.Minute)}
			if tc.squash {
				merged.MergeSHA = "squash-45"
			}
			apply("root-merged", merged)
			reads := answerCarryReads(t, pool, apply, child, tc.holds, tc.failed)
			var want []carryRead
			if tc.read {
				want = []carryRead{{issue: child, base: tc.base, commit: "merge-43", head: "head-45"}}
			}
			if !slices.Equal(reads, want) {
				t.Errorf("the stacked carry reads after #45 merged into main = %+v, want %+v", reads, want)
			}
			check := productionCheck(t, pool, child)
			if tc.opens {
				if check == nil || !check.Open() || check.Number != 45 || check.MergeSHA != merged.MergeSHA {
					t.Errorf("production check of %s after #45 merged into main at %s = %+v, want open on #45's %s: GitHub shows #45's head-45 holding merge-43", child, merged.MergeSHA, check, merged.MergeSHA)
				}
				return
			}
			notice := assertNotShown(t, pool, child, 43, tc.base, childAt, told, check)
			if tc.failed != "" && !strings.Contains(notice, tc.failed) {
				t.Errorf("the notice of the unshown carry = %q, want it to name the failed read %q", notice, tc.failed)
			}
		})
	}
}

// Two children of ACME-0, ACME-1 and ACME-2, merge #43 and #46 into legion/ACME-0.b in the same
// second, at merge-43 and merge-46, and close, so both checks wait on b's branch after that
// second. z, the task that merges, joined b after #43's merge and before #46's, so z's #45, at
// head-45, holds merge-43 and not merge-46. Each read compares the waiting change's own merge
// (waitingMergeCommit: the merged pull request of the wait's issue on its branch into that base),
// not the newest merge into b at the wait's time, which that second holds twice: ACME-1's read
// compares merge-43 and answers ahead, so its check opens on #45; ACME-2's read compares merge-46
// and answers diverged, so no check opens, its wait stands and its architect is told once. The
// control for a single merge at a unique time is legacy_plan above.
//
// The fault it catches is a read that takes the newest merge into the branch for every wait on it,
// under which ACME-2's read compares ACME-1's merge and opens ACME-2's check without its change.
func TestEachWaitOnANeededBranchIsReadByItsOwnMerge(t *testing.T) {
	t.Parallel()
	const root, first, second, repo, task = "ACME-0", "ACME-1", "ACME-2", "acme/widgets", "legion/ACME-0.b"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	pool, apply := stackedJoinTree(t,
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-b"}, state: record.TaskDone},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: []string{"b"},
			state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
	for id, branch := range map[string]string{"b": task, "z": claim.IssueBranch(root)} {
		seedTaskBranch(t, pool, root, id, branch)
	}
	seedAt(t, pool, record.Issue{Key: second, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "second child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "C"}, phase.Merging)
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'acme', $2, $3, 'architect', 1, $4, '', $5, 0, 0, 0, 0)`,
		stackedArchitect(t, second), root, second, "session-"+second, supervise.StateWorking); err != nil {
		t.Fatalf("seed the architect of %s: %v", second, err)
	}
	seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: claim.IssueBranch(root), Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
	seedPR(t, pool, record.PullRequest{Issue: first, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: task, HeadSHA: "head", State: record.PullRequestOpen})
	seedPR(t, pool, record.PullRequest{Issue: second, Repo: repo, Number: 46, Branch: "legion/ACME-2", Base: task, HeadSHA: "head-46", State: record.PullRequestOpen})
	mergeChildAndClose(t, pool, apply, task, childAt)
	apply("second-merged", intake.PullRequestMerged{Repo: repo, Number: 46, HeadSHA: "head-46", MergeSHA: "merge-46", Base: task, MergedAt: childAt})
	apply("second-done", intake.DispatchIssue{Key: second, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
		Status: record.DoneStatus, Title: "second child", Parent: root, Rank: "C", ActorSession: "session-" + root})
	closed := storedIssue(t, pool, second)
	closed.Status, closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, record.DoneStatus, 2
	seedIssue(t, pool, closed)
	assertWaitOfNumber(t, pool, second, 46, task, childAt)
	told := len(noticesOf(t, pool, second, record.PRMergedIntoBaseNotice))

	apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: childAt.Add(2 * time.Minute)})
	holds := map[string][]string{"head-45": {"merge-43"}}
	if reads, want := answerCarryReads(t, pool, apply, first, holds, ""), []carryRead{{issue: first, base: task, commit: "merge-43", head: "head-45"}}; !slices.Equal(reads, want) {
		t.Errorf("%s's stacked carry reads = %+v, want %+v: its own #43's merge", first, reads, want)
	}
	if reads, want := answerCarryReads(t, pool, apply, second, holds, ""), []carryRead{{issue: second, base: task, commit: "merge-46", head: "head-45"}}; !slices.Equal(reads, want) {
		t.Errorf("%s's stacked carry reads = %+v, want %+v: its own #46's merge, not #43's at the same second", second, reads, want)
	}
	if check := productionCheck(t, pool, first); check == nil || !check.Open() || check.Number != 45 {
		t.Errorf("production check of %s after #45 merged into main = %+v, want open on #45: head-45 holds merge-43", first, check)
	}
	assertNotShown(t, pool, second, 46, task, childAt, told, productionCheck(t, pool, second))
}

// A change that reached a needed branch through another branch has no merge of its own pull
// request there, so its read takes the newest merge into that branch at or before the wait's time
// (waitingMergeCommit), and where that time holds two merges with distinct merge commits, or one
// with none, Legion cannot tell which commit holds the change. ACME-1, a child of ACME-0, merges #43
// into legion/ACME-2, the branch of its sibling ACME-2, at 10:00 and closes, so its check waits on
// legion/ACME-2. ACME-2's #47 merges legion/ACME-2 into legion/ACME-0.b at 10:01 at merge-47, which
// moves ACME-1's wait to legion/ACME-0.b after 10:01 (stackedMergePath). z, the task that merges and
// needs b, merges its #45 into main at 10:02; head-45 holds merge-47 and merge-48. Each case:
//   - tie_at_the_newest_time: ACME-3's #48 also merges into legion/ACME-0.b at 10:01, at merge-48.
//     No read is queued, no check opens, the wait stands, and ACME-1's architect is told once
//     that the record holds more than one merge into legion/ACME-0.b at 10:01.
//   - newest_merge_without_a_commit: #47's merge is recorded with no merge commit, and #48 merged
//     into legion/ACME-0.b at 10:00:30, at merge-48. merge-48 is older than the change's arrival,
//     so it is not compared in #47's place: no read, no check, and the architect is told that the
//     merge at 10:01 has no merge commit.
//   - control_one_merge_at_that_time: no #48: the read compares merge-47 with head-45, and the
//     answer ahead opens the check on #45.
//
// The fault it catches is a read of a merge other than the one that brought the change, which can
// compare a merge that does not hold the change and open the check on GitHub's answer for another
// change.
func TestATiedMergeIntoANeededBranchIsNotRead(t *testing.T) {
	t.Parallel()
	const root, child, repo, task = "ACME-0", "ACME-1", "acme/widgets", "legion/ACME-0.b"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	hopAt := childAt.Add(time.Minute)
	for _, tc := range []struct {
		name string
		// hopSHA is #47's merge commit; third, where set, is when #48 merges, at merge-48.
		hopSHA string
		third  time.Time
		why    string
	}{
		{"tie_at_the_newest_time", "merge-47", hopAt, "more than one merge"},
		{"newest_merge_without_a_commit", "", childAt.Add(30 * time.Second), "with no merge commit"},
		{"control_one_merge_at_that_time", "merge-47", time.Time{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply := stackedJoinTree(t,
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-b"}, state: record.TaskDone},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: []string{"b"},
					state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
			for id, branch := range map[string]string{"b": task, "z": claim.IssueBranch(root)} {
				seedTaskBranch(t, pool, root, id, branch)
			}
			for _, sibling := range []string{"ACME-2", "ACME-3"} {
				seedAt(t, pool, record.Issue{Key: sibling, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
					DefaultBranch: "main", Title: "sibling", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "C"}, phase.Merging)
				if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation,
					session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, 'acme', $2, $3, 'architect', 1, $4, '', $5, 0, 0, 0, 0)`,
					stackedArchitect(t, sibling), root, sibling, "session-"+sibling, supervise.StateWorking); err != nil {
					t.Fatalf("seed the architect of %s: %v", sibling, err)
				}
			}
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: claim.IssueBranch(root), Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: "legion/ACME-2", HeadSHA: "head", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: "ACME-2", Repo: repo, Number: 47, Branch: "legion/ACME-2", Base: task, HeadSHA: "head-47", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: "ACME-3", Repo: repo, Number: 48, Branch: "legion/ACME-3", Base: task, HeadSHA: "head-48", State: record.PullRequestOpen})
			mergeChildAndClose(t, pool, apply, "legion/ACME-2", childAt)
			apply("sibling-merged", intake.PullRequestMerged{Repo: repo, Number: 47, HeadSHA: "head-47", MergeSHA: tc.hopSHA, Base: task, MergedAt: hopAt})
			if !tc.third.IsZero() {
				apply("third-merged", intake.PullRequestMerged{Repo: repo, Number: 48, HeadSHA: "head-48", MergeSHA: "merge-48", Base: task, MergedAt: tc.third})
			}
			assertWaitOf(t, pool, child, task, hopAt)
			told := len(noticesOf(t, pool, child, record.PRMergedIntoBaseNotice))

			apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: hopAt.Add(time.Minute)})
			reads := answerCarryReads(t, pool, apply, child, map[string][]string{"head-45": {"merge-47", "merge-48"}}, "")
			check := productionCheck(t, pool, child)
			if tc.why == "" {
				if want := []carryRead{{issue: child, base: task, commit: "merge-47", head: "head-45"}}; !slices.Equal(reads, want) {
					t.Errorf("stacked carry reads of %s = %+v, want %+v: the one merge into %s at %s", child, reads, want, task, hopAt)
				}
				if check == nil || !check.Open() || check.Number != 45 {
					t.Errorf("production check of %s = %+v, want open on #45, whose head holds merge-47", child, check)
				}
				return
			}
			if len(reads) != 0 {
				t.Errorf("stacked carry reads of %s = %+v, want none: the record cannot tell which commit of %s at %s holds the change", child, reads, task, hopAt)
			}
			reason := assertNotShown(t, pool, child, 43, task, hopAt, told, check)
			if !strings.Contains(reason, tc.why) || !strings.Contains(reason, hopAt.Format(time.RFC3339)) {
				t.Errorf("the notice of %s's unshown carry = %q, want it to say %q of the merge at %s", child, reason, tc.why, hopAt.Format(time.RFC3339))
			}
		})
	}
}

// A read compares the child's own merge at the wait's time only where every such merge the record
// holds names one merge commit (waitingMergeCommit), and tells the architect once though two rows
// hold the wait. ACME-1 has two pull requests from legion/ACME-1 merged into legion/ACME-0.b at
// 10:00, #41 and #43 (merge-43), and closes, so both rows hold its wait on legion/ACME-0.b after
// 10:00 (record.Store.SetStackedCheckWait); z, the task that merges, merges its #45 into main, and
// head-45 holds merge-41 and merge-43. Each case runs live, where ACME-1 stays done, and kept,
// where it holds a person's todo while #45 merges and a person's triage keeps it closed:
//   - distinct_commits: #41's merge commit is merge-41. No read is queued, no check opens, the wait
//     stands, and the architect is told once that the record holds no one merge commit.
//   - one_without_a_commit: #41's merge has no recorded commit. The same.
//   - control_one_commit: #41's merge commit is merge-43 too. One read of merge-43 opens the check
//     on #45.
//
// The faults it catches are a read of whichever own merge comes first, which can compare a commit
// that does not hold the change, and a wait read once for each row that holds it (appendWaits).
func TestAnOwnMergeAtTheWaitsTimeIsReadOnlyByOneCommit(t *testing.T) {
	t.Parallel()
	const root, child, repo, task = "ACME-0", "ACME-1", "acme/widgets", "legion/ACME-0.b"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ name, other string }{
		{"distinct_commits", "merge-41"},
		{"one_without_a_commit", ""},
		{"control_one_commit", "merge-43"},
	} {
		for _, kept := range []bool{false, true} {
			name := tc.name
			if kept {
				name += "_kept"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				pool, apply := stackedJoinTree(t,
					planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-b"}, state: record.TaskDone},
					planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: []string{"b"},
						state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
				for id, branch := range map[string]string{"b": task, "z": claim.IssueBranch(root)} {
					seedTaskBranch(t, pool, root, id, branch)
				}
				seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: claim.IssueBranch(root), Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
				seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 41, Branch: "legion/ACME-1", Base: task, HeadSHA: "head-41",
					State: record.PullRequestMerged, MergeSHA: tc.other, MergedAt: childAt, MergedIntoIssueBase: true})
				seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: task, HeadSHA: "head", State: record.PullRequestOpen})
				mergeChildAndClose(t, pool, apply, task, childAt)
				if kept {
					todo := storedIssue(t, pool, child)
					todo.Status, todo.DispatchStatus, todo.LastDispatchSeq = "todo", "todo", 3
					seedIssue(t, pool, todo)
					seedRecord(t, pool, func(tx pgx.Tx) error {
						_, err := record.NewStore().QueueMergeRead(t.Context(), tx, record.MergeRead{Issue: child, Generation: todo.Generation,
							Requester: record.RequesterPerson, Request: "Do more.", Person: "person-1"}, childAt.Add(time.Minute))
						return err
					})
				}
				told := len(noticesOf(t, pool, child, record.PRMergedIntoBaseNotice))
				apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: childAt.Add(2 * time.Minute)})
				if kept {
					if check := productionCheck(t, pool, child); check != nil {
						t.Fatalf("production check of %s under its todo = %+v, want none", child, check)
					}
					if n := len(noticesOf(t, pool, child, record.PRMergedIntoBaseNotice)); n != told {
						t.Fatalf("%s's %s notices under its todo = %d, want %d", child, record.PRMergedIntoBaseNotice, n, told)
					}
					apply("person-triage-4", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 4, Type: "issue.updated",
						Status: "triage", Title: "child", Parent: root, Rank: "B", PersonActor: "person-1"})
					if stood := storedIssue(t, pool, child); stood.Phase != phase.Done || stood.Status != record.DoneStatus {
						t.Fatalf("%s after the person's triage stands at %s, %q, want kept closed at done", child, stood.Phase, stood.Status)
					}
				}
				reads := answerCarryReads(t, pool, apply, child, map[string][]string{"head-45": {"merge-41", "merge-43"}}, "")
				check := productionCheck(t, pool, child)
				if tc.other == "merge-43" {
					if want := []carryRead{{issue: child, base: task, commit: "merge-43", head: "head-45"}}; !slices.Equal(reads, want) {
						t.Errorf("stacked carry reads of %s = %+v, want %+v: both own merges name merge-43", child, reads, want)
					}
					if check == nil || !check.Open() || check.Number != 45 {
						t.Errorf("production check of %s = %+v, want open on #45, whose head holds merge-43", child, check)
					}
					return
				}
				if len(reads) != 0 {
					t.Errorf("stacked carry reads of %s = %+v, want none: its merges at %s name no one commit", child, reads, childAt)
				}
				reason := assertNotShown(t, pool, child, 43, task, childAt, told, check)
				if !strings.Contains(reason, "no one merge commit") || !strings.Contains(reason, childAt.Format(time.RFC3339)) {
					t.Errorf("the notice of %s's unshown carry = %q, want it to say the record holds no one merge commit at %s", child, reason, childAt.Format(time.RFC3339))
				}
			})
		}
	}
}

// A child that closes after the merge of the task that merges still gets its stacked carry read
// (carryIfAlreadyMerged). ACME-0's plan: z, the task that merges, on legion/ACME-0, needs b on
// legion/ACME-0.b. ACME-1, a child of ACME-0, merges #43 into legion/ACME-0.b at merge-43, and
// z's #45, at head-45, merges legion/ACME-0 into main two minutes later. Each case:
//   - closes_after_the_merge_held: ACME-1 closes after #45's merge, when openStackedChecks has
//     already read the waits on b's branch and found none of ACME-1's. Its close writes the wait
//     and queues one read of merge-43 against head-45; head-45 holds merge-43 (ahead), so the
//     check opens on #45.
//   - closes_after_the_merge_not_held: the same, and head-45 does not hold merge-43 (diverged):
//     no check, the wait stands, one notice.
//   - control_closes_before_the_merge: ACME-1 closes first, the order the other tests use: the same
//     one read at #45's merge, and the check opens on #45.
//   - control_wait_newer_than_the_merge: ACME-1 merges #43 into b's branch a minute after #45's
//     merge and closes: its wait is newer than that merge, which cannot carry it, so no read is
//     queued and the wait stands on b's branch.
//
// The fault it catches is a close after the merge of the task that merges that queues no read of
// that merge, so no check opens on #45 though head-45 holds merge-43.
func TestAChildClosedAfterTheMergeOfTheTaskThatMergesIsStillRead(t *testing.T) {
	t.Parallel()
	const root, child, repo, task = "ACME-0", "ACME-1", "acme/widgets", "legion/ACME-0.b"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	rootAt := childAt.Add(2 * time.Minute)
	held := map[string][]string{"head-45": {"merge-43"}}
	for _, tc := range []struct {
		name       string
		closeFirst bool
		// late merges #43 a minute after #45's merge.
		late  bool
		holds map[string][]string
		read  bool
		opens bool
	}{
		{name: "closes_after_the_merge_held", holds: held, read: true, opens: true},
		{name: "closes_after_the_merge_not_held", read: true},
		{name: "control_closes_before_the_merge", closeFirst: true, holds: held, read: true, opens: true},
		{name: "control_wait_newer_than_the_merge", late: true, holds: held},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply := stackedJoinTree(t,
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-b"}, state: record.TaskDone},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: []string{"b"},
					state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
			for id, branch := range map[string]string{"b": task, "z": claim.IssueBranch(root)} {
				seedTaskBranch(t, pool, root, id, branch)
			}
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: claim.IssueBranch(root), Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: task, HeadSHA: "head", State: record.PullRequestOpen})
			mergedAt := childAt
			if tc.late {
				mergedAt = rootAt.Add(time.Minute)
				apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: rootAt})
			}
			apply("child-merged", intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: task, MergedAt: mergedAt})
			closeChild := func() {
				t.Helper()
				apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
					Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B", ActorSession: "session-" + root})
				closed := storedIssue(t, pool, child)
				// The admission stub does not record the Dispatch observation.
				closed.Status, closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, record.DoneStatus, 2
				seedIssue(t, pool, closed)
			}
			if tc.closeFirst {
				closeChild()
			}
			if !tc.late {
				apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: rootAt})
			}
			if !tc.closeFirst {
				closeChild()
			}
			told := len(noticesOf(t, pool, child, record.PRMergedIntoBaseNotice))
			reads := answerCarryReads(t, pool, apply, child, tc.holds, "")
			var want []carryRead
			if tc.read {
				want = []carryRead{{issue: child, base: task, commit: "merge-43", head: "head-45"}}
			}
			if !slices.Equal(reads, want) {
				t.Errorf("stacked carry reads of %s = %+v, want %+v", child, reads, want)
			}
			check := productionCheck(t, pool, child)
			switch {
			case tc.opens:
				if check == nil || !check.Open() || check.Number != 45 {
					t.Errorf("production check of %s = %+v, want open on #45, whose head holds merge-43", child, check)
				}
			case tc.read:
				assertNotShown(t, pool, child, 43, task, childAt, told, check)
			default:
				if check != nil {
					t.Errorf("production check of %s = %+v, want none: #45's merge came before its wait", child, check)
				}
				assertWaitOf(t, pool, child, task, mergedAt)
			}
		})
	}
}

// A hop that moves a wait onto a needed branch after the merge of the task that merges was applied
// still gets its stacked carry read (carryWait, carryIfAlreadyMerged). ACME-1, a child of ACME-0,
// merges #43 into legion/ACME-2, the branch of its sibling ACME-2, at 10:00 and closes, so its
// check waits on legion/ACME-2. ACME-2's #50, whose head is legion/ACME-2, merges into
// legion/ACME-0.b at 10:01 at merge-50, which moves the wait onto b's branch after 10:01. z's #45,
// at head-45, which holds merge-50, merges legion/ACME-0 into main at 10:02. Each case:
//   - merge_of_the_task_that_merges_applied_first: GitHub delivers #45's event before #50's, so
//     #45's merge found no wait on b; the hop then moves the wait there and queues one read of
//     merge-50 against head-45, and the answer ahead opens the check on #45.
//   - control_in_merge_order: #50's event first: #45's merge queues the same one read.
//
// The fault it catches is a hop applied after the merge that may carry the wait that queues no read
// of that merge, so no check opens on #45 though head-45 holds merge-50.
func TestAHopOntoANeededBranchAfterTheMergeIsStillRead(t *testing.T) {
	t.Parallel()
	const root, child, middle, repo, task = "ACME-0", "ACME-1", "ACME-2", "acme/widgets", "legion/ACME-0.b"
	const middleBranch = "legion/ACME-2"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		mergeFirst bool
	}{
		{"merge_of_the_task_that_merges_applied_first", true},
		{"control_in_merge_order", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply := stackedJoinTree(t,
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-b"}, state: record.TaskDone},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: []string{"b"},
					state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
			for id, branch := range map[string]string{"b": task, "z": claim.IssueBranch(root)} {
				seedTaskBranch(t, pool, root, id, branch)
			}
			seedAt(t, pool, record.Issue{Key: middle, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "middle", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "C"}, phase.Implementing)
			seedPR(t, pool, record.PullRequest{Issue: middle, Repo: repo, Number: 50, Branch: middleBranch, Base: task, HeadSHA: "head-50", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: claim.IssueBranch(root), Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: middleBranch, HeadSHA: "head", State: record.PullRequestOpen})
			mergeChildAtAndClose(t, pool, apply, middleBranch, "merge-43", childAt)
			hop := intake.PullRequestMerged{Repo: repo, Number: 50, HeadSHA: "head-50", MergeSHA: "merge-50", Base: task, MergedAt: childAt.Add(time.Minute)}
			carry := intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: childAt.Add(2 * time.Minute)}
			if tc.mergeFirst {
				apply("root-merged", carry)
				apply("middle-merged", hop)
			} else {
				apply("middle-merged", hop)
				apply("root-merged", carry)
			}
			reads := answerCarryReads(t, pool, apply, child, map[string][]string{"head-45": {"merge-50"}}, "")
			if want := []carryRead{{issue: child, base: task, commit: "merge-50", head: "head-45"}}; !slices.Equal(reads, want) {
				t.Errorf("stacked carry reads of %s = %+v, want %+v", child, reads, want)
			}
			if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.Number != 45 {
				t.Errorf("production check of %s = %+v, want open on #45, whose head holds merge-50", child, check)
			}
		})
	}
}

// A wait whose branch merges into another issue's branch and comes back onto it is read at a keep,
// as live carry reads it, by the merge that brought it back. ACME-1 merges #43 into legion/ACME-0.b
// and closes; #44 merges legion/ACME-0.b into legion/ACME-2 at 10:01, ACME-2's #50 merges
// legion/ACME-2 back into legion/ACME-0.b at 10:02 at merge-50, and z's #45 merges legion/ACME-0
// into main. The wait stands on legion/ACME-0.b after 10:02, and one read compares merge-50 with
// head-45, which holds it, and opens the check on #45. The cases cross #43's merge commit, merge-43
// or none recorded, with the route: live, where ACME-1 stays done, or during_todo_then_keep, where
// it holds a person's todo across the three merges and a person's triage keeps it closed. The
// faults it catches are a keep whose walk comes back to the wait's branch and keeps the wait's old
// time with no read (carryWait), and a read of the child's own merge, older than the wait, in place
// of #50's; either way no check opens on #45.
func TestAKeepReadsAWaitThatReturnedToItsNeededBranch(t *testing.T) {
	t.Parallel()
	const root, child, middle, repo = "ACME-0", "ACME-1", "ACME-2", "acme/widgets"
	const task, middleBranch = "legion/ACME-0.b", "legion/ACME-2"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	backAt := childAt.Add(2 * time.Minute)
	for _, own := range []string{"merge-43", ""} {
		for _, route := range []string{"live", "during_todo_then_keep"} {
			name := route
			if own == "" {
				name = "unrecorded_own_merge_" + route
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				pool, apply := stackedJoinTree(t,
					planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-b"}, state: record.TaskDone},
					planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: []string{"b"},
						state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
				seedTaskBranch(t, pool, root, "b", task)
				seedTaskBranch(t, pool, root, "z", claim.IssueBranch(root))
				seedAt(t, pool, record.Issue{Key: middle, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
					DefaultBranch: "main", Title: "middle", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "C"}, phase.Implementing)
				seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: task, HeadSHA: "head", State: record.PullRequestOpen})
				seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 44, Branch: task, Base: middleBranch, HeadSHA: "head-44", State: record.PullRequestOpen})
				seedPR(t, pool, record.PullRequest{Issue: middle, Repo: repo, Number: 50, Branch: middleBranch, Base: task, HeadSHA: "head-50", State: record.PullRequestOpen})
				seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: claim.IssueBranch(root), Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
				mergeChildAtAndClose(t, pool, apply, task, own, childAt)
				if route != "live" {
					todo := storedIssue(t, pool, child)
					todo.Status, todo.DispatchStatus, todo.LastDispatchSeq = "todo", "todo", 3
					seedIssue(t, pool, todo)
					seedRecord(t, pool, func(tx pgx.Tx) error {
						_, err := record.NewStore().QueueMergeRead(t.Context(), tx, record.MergeRead{Issue: child, Generation: todo.Generation,
							Requester: record.RequesterPerson, Request: "Do more.", Person: "person-1"}, childAt.Add(30*time.Second))
						return err
					})
				}
				apply("task-to-middle", intake.PullRequestMerged{Repo: repo, Number: 44, HeadSHA: "head-44", MergeSHA: "merge-44", Base: middleBranch, MergedAt: childAt.Add(time.Minute)})
				apply("middle-to-task", intake.PullRequestMerged{Repo: repo, Number: 50, HeadSHA: "head-50", MergeSHA: "merge-50", Base: task, MergedAt: backAt})
				apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: childAt.Add(3 * time.Minute)})
				if route != "live" {
					assertWaitOfNumber(t, pool, child, 43, task, childAt)
					if rows := issueOutboxOf(t, pool, child, string(record.OutboxKindStackedCarryRead)); len(rows) != 0 {
						t.Fatalf("under todo: %d queued reads, want none", len(rows))
					}
					apply("person-triage-4", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 4, Type: "issue.updated",
						Status: "triage", Title: "child", Parent: root, Rank: "B", PersonActor: "person-1"})
					if kept := storedIssue(t, pool, child); kept.Phase != phase.Done || kept.Status != record.DoneStatus {
						t.Fatalf("after keep: issue at %s/%s, want done", kept.Phase, kept.Status)
					}
				}
				assertWaitOfNumber(t, pool, child, 43, task, backAt)
				reads := answerCarryReads(t, pool, apply, child, map[string][]string{"head-45": {"merge-50"}}, "")
				if want := []carryRead{{issue: child, base: task, commit: "merge-50", head: "head-45"}}; !slices.Equal(reads, want) {
					t.Errorf("stacked carry reads of %s = %+v, want %+v: #50 brought the change back onto %s at the wait's time", child, reads, want, task)
				}
				if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.Number != 45 {
					t.Errorf("production check of %s = %+v, want open on #45", child, check)
				}
			})
		}
	}
}

// A join made of the branch a wait is on leaves the wait and its time as they were (carryWait,
// stackedMergePath): the change has been on that branch since the merge that brought it there.
// ACME-0's plan: z, the task that merges, on legion/ACME-0, needs b on legion/ACME-0.b, which needs
// a and c, so b's own #44 is based on its join branch legion/ACME-0.b.join, the join made of b's
// own head. ACME-1, a child of ACME-0, merges #43 into legion/ACME-0.b at 10:00 at merge-43, and
// z's #45, at head-45, which holds merge-43, merges legion/ACME-0 into main at 10:02. #44 merges
// into legion/ACME-0.b.join at 10:03. Each case:
//   - own_head_join_while_the_read_is_pending: ACME-1 closes first; #45's merge queues the read,
//     then #44's merge comes before its answer: the wait stays on b after 10:00, so the read still
//     finds it, and the answer ahead opens the check on #45.
//   - close_after_both: ACME-1 closes after both merges. Its close follows #43 onto b and #44 into
//     the join made of b's head, so the wait is on b after #43's merge at 10:00, the time the
//     change reached b, not #44's; #45 merged after that, so the close queues the read and the
//     answer opens the check on #45.
//   - control_no_head_join: no #44 merge, ACME-1 closed first: the read's answer opens the check.
//
// The case where #44's event comes before #45's is own_head_join_applied_before_the_merge of
// TestTheMergeOfTheTaskThatMergesCarriesAWaitOnANeededTasksBranch.
//
// The fault it catches is an own-head join that moves the wait's time to its own merge, so a pending
// read finds its wait moved and opens no check, or a close reads the wait as later than #45's merge
// and queues no read.
func TestAJoinMadeOfTheWaitedBranchLeavesTheWaitAsItWas(t *testing.T) {
	t.Parallel()
	const root, child, repo, task = "ACME-0", "ACME-1", "acme/widgets", "legion/ACME-0.b"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	rootMerged := intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: childAt.Add(2 * time.Minute)}
	headJoined := intake.PullRequestMerged{Repo: repo, Number: 44, HeadSHA: "head-44", MergeSHA: "merge-44", Base: task + claim.JoinBranchSuffix,
		MergedAt: childAt.Add(3 * time.Minute)}
	for _, tc := range []struct {
		name string
		// order is the facts applied after #43's merge: close (ACME-1's close), root (#45's
		// merge) and join (#44's merge).
		order []string
	}{
		{"own_head_join_while_the_read_is_pending", []string{"close", "root", "join"}},
		{"close_after_both", []string{"root", "join", "close"}},
		{"control_no_head_join", []string{"close", "root"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply := stackedJoinTree(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-a"}, state: record.TaskDone},
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-c"}, state: record.TaskDone},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-b"}, needs: []string{"a", "c"}, state: record.TaskDone},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: []string{"b"},
					state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
			for id, branch := range map[string]string{"a": "legion/ACME-0.a", "c": "legion/ACME-0.c", "b": task, "z": claim.IssueBranch(root)} {
				seedTaskBranch(t, pool, root, id, branch)
			}
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 44, Branch: task, Base: task + claim.JoinBranchSuffix, HeadSHA: "head-44", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: claim.IssueBranch(root), Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: task, HeadSHA: "head", State: record.PullRequestOpen})
			apply("child-merged", intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: task, MergedAt: childAt})
			closed := false
			for _, step := range tc.order {
				switch step {
				case "close":
					apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
						Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B", ActorSession: "session-" + root})
					stored := storedIssue(t, pool, child)
					// The admission stub does not record the Dispatch observation.
					stored.Status, stored.DispatchStatus, stored.LastDispatchSeq = record.DoneStatus, record.DoneStatus, 2
					seedIssue(t, pool, stored)
					closed = true
				case "root":
					apply("root-merged", rootMerged)
				case "join":
					apply("task-head-joined", headJoined)
					if closed {
						assertWaitOf(t, pool, child, task, childAt)
					}
				}
			}
			reads := answerCarryReads(t, pool, apply, child, map[string][]string{"head-45": {"merge-43"}}, "")
			if want := []carryRead{{issue: child, base: task, commit: "merge-43", head: "head-45"}}; !slices.Equal(reads, want) {
				t.Errorf("stacked carry reads of %s = %+v, want %+v", child, reads, want)
			}
			if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.Number != 45 {
				t.Errorf("production check of %s = %+v, want open on #45, whose head holds merge-43", child, check)
			}
		})
	}
}

// A carrying merge is not replayed when its child returns to done, so losing the queued read
// must not leave the child's production check unopened. Cases, after z's #45 merges legion/ACME-0
// into main and queues ACME-1's read:
//   - backlog_then_done: the backlog drops the read, and the done asks it again.
//   - todo_then_triage: the read runs under the todo and decides nothing; the triage that keeps
//     ACME-1 closed asks it again.
//   - todo_then_triage_before_its_read: the read still waits at the triage, which asks the same
//     read, so one read is answered, not two.
//   - todo_then_triage_after_parent_repo_correction: the read still waits at the triage, and a
//     correction of ACME-0's repository leaves the triage no merge to read again by. The waiting
//     read stands and is answered once, and its answer leaves the wait standing with a notice,
//     since the record no longer holds #45 as ACME-0's.
func TestEachReturnToDoneAsksTheStackedCarryReadAgain(t *testing.T) {
	t.Parallel()
	const root, child, repo, task = "ACME-0", "ACME-1", "acme/widgets", "legion/ACME-0.b"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	rootAt := childAt.Add(2 * time.Minute)
	held := map[string][]string{"head-45": {"merge-43"}}
	for _, name := range []string{"backlog_then_done", "todo_then_triage", "todo_then_triage_before_its_read", "todo_then_triage_after_parent_repo_correction"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, apply := stackedJoinTree(t,
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-b"}, state: record.TaskDone},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: []string{"b"},
					state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
			for id, branch := range map[string]string{"b": task, "z": claim.IssueBranch(root)} {
				seedTaskBranch(t, pool, root, id, branch)
			}
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: claim.IssueBranch(root), Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: task, HeadSHA: "head", State: record.PullRequestOpen})
			mergeChildAndClose(t, pool, apply, task, childAt)
			seq := int64(2)
			move := func(status string) {
				t.Helper()
				seq++
				apply("person-"+status, intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: seq, Type: "issue.updated",
					Status: status, Title: "child", Parent: root, Rank: "B", PersonActor: "person-1"})
			}
			// The admission stub leaves the observation to the test after a leave.
			observe := func(status string) {
				t.Helper()
				moved := storedIssue(t, pool, child)
				moved.Status, moved.DispatchStatus, moved.LastDispatchSeq = status, status, seq
				seedIssue(t, pool, moved)
			}
			apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: rootAt})
			switch name {
			case "backlog_then_done":
				move("backlog")
				observe("backlog")
				if rows := issueOutboxOf(t, pool, child, string(record.OutboxKindStackedCarryRead)); len(rows) != 0 {
					t.Fatalf("stacked carry reads of %s after its backlog = %d, want none: the leave spent its wait", child, len(rows))
				}
				move(record.DoneStatus)
				observe(record.DoneStatus)
			case "todo_then_triage", "todo_then_triage_before_its_read", "todo_then_triage_after_parent_repo_correction":
				todo := storedIssue(t, pool, child)
				seq++
				todo.Status, todo.DispatchStatus, todo.LastDispatchSeq = "todo", "todo", seq
				seedIssue(t, pool, todo)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					_, err := record.NewStore().QueueMergeRead(t.Context(), tx, record.MergeRead{Issue: child, Generation: todo.Generation,
						Requester: record.RequesterPerson, Request: "Do more.", Person: "person-1"}, rootAt)
					return err
				})
				if name == "todo_then_triage" {
					if reads := answerCarryReads(t, pool, apply, child, held, ""); len(reads) != 1 {
						t.Fatalf("stacked carry reads of %s under its todo = %+v, want the one #45's merge queued", child, reads)
					}
				}
				if check := productionCheck(t, pool, child); check != nil {
					t.Fatalf("production check of %s under its todo = %+v, want none: the read decides nothing there", child, check)
				}
				if name == "todo_then_triage_after_parent_repo_correction" {
					parent := storedIssue(t, pool, root)
					const corrected = "acme/renamed-work"
					apply("parent-repository-corrected", readAt(intake.DispatchIssue{Key: root, Seq: parent.LastDispatchSeq + 1,
						Type: "issue.updated", Status: parent.Status, ResolvedRepo: corrected, Title: parent.Title, Rank: parent.Rank}, corrected, "trunk"))
					updated := storedIssue(t, pool, root)
					if updated.GitHubRepo != corrected || updated.DefaultBranch != "trunk" || storedIssue(t, pool, child).GitHubRepo != repo {
						t.Fatalf("repository correction did not move only the parent: parent=%s/%s, child=%s", updated.GitHubRepo, updated.DefaultBranch, storedIssue(t, pool, child).GitHubRepo)
					}
					if rows := issueOutboxOf(t, pool, child, string(record.OutboxKindStackedCarryRead)); len(rows) != 1 {
						t.Fatalf("queued reads after the parent's repository change = %d, want one", len(rows))
					}
				}
				move("triage")
				if kept := storedIssue(t, pool, child); kept.Phase != phase.Done || kept.Status != record.DoneStatus {
					t.Fatalf("%s after the person's triage stands at %s, %q, want kept closed at done", child, kept.Phase, kept.Status)
				}
			}
			if name == "todo_then_triage_after_parent_repo_correction" {
				told := len(noticesOf(t, pool, child, record.PRMergedIntoBaseNotice))
				reads := answerCarryReads(t, pool, apply, child, held, "")
				if want := []carryRead{{issue: child, base: task, commit: "merge-43", head: "head-45"}}; !slices.Equal(reads, want) {
					t.Fatalf("stacked carry reads of %s after the repository correction = %+v, want %+v", child, reads, want)
				}
				notice := assertNotShown(t, pool, child, 43, task, childAt, told, productionCheck(t, pool, child))
				if why := "the record no longer holds acme/widgets#45 merged at the head head-45"; !strings.Contains(notice, why) {
					t.Errorf("the notice of %s's unshown carry = %q, want it to say %q", child, notice, why)
				}
				return
			}
			reads := answerCarryReads(t, pool, apply, child, held, "")
			if want := []carryRead{{issue: child, base: task, commit: "merge-43", head: "head-45"}}; !slices.Equal(reads, want) {
				t.Errorf("stacked carry reads of %s after its return to done = %+v, want %+v", child, reads, want)
			}
			if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.Number != 45 {
				t.Errorf("production check of %s = %+v, want open on #45, whose head holds merge-43", child, check)
			}
		})
	}
}

// A return to done by a keep carries a wait whose own base merged while the issue was not done, as
// a close at done does: ACME-1 merges #43 into legion/ACME-0 and closes, holds a person's todo, and
// ACME-0's #42 merges legion/ACME-0 into main under that todo. A person's triage keeps ACME-1
// closed, and its check opens on #42. In another_pull_request_on_its_branch, #47 opens from
// ACME-1's branch into main under the todo and ranks before the stacked #43 as ACME-1's pull
// request, so the keep must carry from the wait itself, not from the run's merge. In
// a_merged_row_with_no_base, the record also holds ACME-0's #46 merged from legion/ACME-0 with no
// base, between #43's merge and #42's, which no live merge carries from, so neither does the keep.
func TestAKeptChildIsCarriedByTheMergeOfItsBaseUnderItsTodo(t *testing.T) {
	t.Parallel()
	const root, child, repo, base = "ACME-0", "ACME-1", "acme/widgets", "legion/ACME-0"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{"merge_of_its_base", "another_pull_request_on_its_branch", "a_merged_row_with_no_base"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, apply := stackedJoinTree(t)
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 42, Branch: base, Base: "main", HeadSHA: "head", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: base, HeadSHA: "head", State: record.PullRequestOpen})
			mergeChildAndClose(t, pool, apply, base, childAt)
			todo := storedIssue(t, pool, child)
			todo.Status, todo.DispatchStatus, todo.LastDispatchSeq = "todo", "todo", 3
			seedIssue(t, pool, todo)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, err := record.NewStore().QueueMergeRead(t.Context(), tx, record.MergeRead{Issue: child, Generation: todo.Generation,
					Requester: record.RequesterPerson, Request: "Do more.", Person: "person-1"}, childAt.Add(time.Minute))
				return err
			})
			if name == "another_pull_request_on_its_branch" {
				apply("child-second-open", intake.PullRequestOpened{Repo: repo, Number: 47, Branch: "legion/ACME-1",
					Base: "main", HeadSHA: "head-47", UpdatedAt: childAt.Add(90 * time.Second)})
				assertWaitOfNumber(t, pool, child, 43, base, childAt)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					own, err := record.NewStore().MergePullRequestRow(t.Context(), tx, child)
					if err != nil {
						return err
					}
					if own == nil || own.Number != 47 || own.State != record.PullRequestOpen {
						t.Fatalf("%s's ranked pull request = %+v, want the open #47", child, own)
					}
					return nil
				})
			}
			if name == "a_merged_row_with_no_base" {
				seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 46, Branch: base, HeadSHA: "head-46", State: record.PullRequestMerged,
					MergeSHA: "merge-46", MergedAt: childAt.Add(90 * time.Second)})
			}
			apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head", MergeSHA: "merge-42", Base: "main", MergedAt: childAt.Add(2 * time.Minute)})
			if check := productionCheck(t, pool, child); check != nil {
				t.Fatalf("production check of %s under its todo = %+v, want none: a merge carries no wait of an issue not closed as done", child, check)
			}
			apply("person-triage-4", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 4, Type: "issue.updated",
				Status: "triage", Title: "child", Parent: root, Rank: "B", PersonActor: "person-1"})
			if kept := storedIssue(t, pool, child); kept.Phase != phase.Done || kept.Status != record.DoneStatus {
				t.Fatalf("%s after the person's triage stands at %s, %q, want kept closed at done", child, kept.Phase, kept.Status)
			}
			if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.Number != 42 {
				t.Errorf("production check of %s after the person's triage = %+v, want open on #42, the merge of %s into main", child, check, base)
			}
		})
	}
}

// A Dispatch repair must not make a closed parent wait for a new production check of its own
// merge. A stacked check can still open once the parent is done again and its base has merged.
func TestAReopenedParentCarriesItsStackedWaitWhenItClosesAgain(t *testing.T) {
	t.Parallel()
	const root, parent, child, repo, base = "ACME-0", "ACME-1", "ACME-2", "acme/widgets", "legion/ACME-0"
	for _, scenario := range []string{"base_merged_during_repair", "base_merged_after_repair", "closed_without_a_merge"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
			pool, apply := stackedJoinTree(t)
			stacked := scenario != "closed_without_a_merge"
			if stacked {
				seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 42, Branch: base, Base: "main", HeadSHA: "head", State: record.PullRequestOpen})
				seedPR(t, pool, record.PullRequest{Issue: parent, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: base, HeadSHA: "head", State: record.PullRequestOpen})
				mergeChildAndClose(t, pool, apply, base, childAt)
			} else {
				apply("person-closed-parent", intake.DispatchIssue{Key: parent, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
					Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B", PersonActor: "person-1", StatusChanged: true})
				closed := storedIssue(t, pool, parent)
				if closed.Phase != phase.Done || closed.Merge.Complete() {
					t.Fatalf("person's close left %s at phase %s with merge %+v; want done without a merge", parent, closed.Phase, closed.Merge)
				}
				// As in mergeChildAndClose, mirror the status observation the admission stub omits.
				closed.Status, closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, record.DoneStatus, 2
				seedIssue(t, pool, closed)
			}
			if check := productionCheck(t, pool, parent); check != nil {
				t.Fatalf("%s before Dispatch repair has a production check: %+v", parent, check)
			}
			writesBefore := len(statusWrites(t, pool, parent))

			apply("parent-reopened", intake.DispatchIssue{Key: parent, ResolvedRepo: repo, Seq: 3, Type: "issue.updated",
				Status: "in_progress", Title: "child", Parent: root, Rank: "B", ParentReopened: true, StatusChanged: true})
			reopened := storedIssue(t, pool, parent)
			wait, err := storedWaitOf(reopened)
			if err != nil || !wait.ReopenedParent || reopened.Phase != phase.Done ||
				reopened.Status != "in_progress" || reopened.DispatchStatus != "in_progress" {
				t.Fatalf("after Dispatch reopens %s: phase=%s status=%s shown=%s wait=%+v err=%v; want a reopened wait at phase done",
					parent, reopened.Phase, reopened.Status, reopened.DispatchStatus, wait, err)
			}
			answer := answerOf(parent, []dispatch.IssueChild{{Key: child, Status: "backlog", SubtreeTotal: 1}})
			apply("read-open-descendant", intake.CloseChecksRead{Issue: parent, Generation: reopened.Generation, ReadAt: wait.Entered.Add(time.Second), Answer: &answer})

			mergeBase := func() {
				apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head", MergeSHA: "merge-42",
					Base: "main", MergedAt: childAt.Add(2 * time.Minute)})
			}
			if scenario == "base_merged_during_repair" {
				mergeBase()
			}
			if current := storedIssue(t, pool, parent); current.Status != "in_progress" {
				t.Fatalf("%s with an open descendant shows %s, want in_progress", parent, current.Status)
			}
			if check := productionCheck(t, pool, parent); check != nil {
				t.Fatalf("a production check opened while %s was reopened: %+v", parent, check)
			}

			answer = answerOf(parent, []dispatch.IssueChild{{Key: child, Status: record.DoneStatus, SubtreeDone: 1, SubtreeTotal: 1}})
			apply("read-closed-descendant", intake.CloseChecksRead{Issue: parent, Generation: reopened.Generation,
				ReadAt: wait.Entered.Add(2 * time.Second), Answer: &answer})
			closed := storedIssue(t, pool, parent)
			if closed.Phase != phase.Done || closed.Status != record.DoneStatus || closed.Generation != reopened.Generation {
				t.Fatalf("%s after its last descendant closed: phase=%s status=%s generation=%d wait=%s; want done in generation %d",
					parent, closed.Phase, closed.Status, closed.Generation, closed.CloseWait, reopened.Generation)
			}
			if writes := statusWrites(t, pool, parent); len(writes) != writesBefore+1 || writes[writesBefore].Status != record.DoneStatus {
				t.Fatalf("%s has status writes %+v after the repair; want exactly one done after the first %d writes", parent, writes, writesBefore)
			}
			if scenario == "base_merged_after_repair" {
				if check := productionCheck(t, pool, parent); check != nil {
					t.Fatalf("%s closed before its base merged, but a check opened: %+v", parent, check)
				}
				mergeBase()
			}
			check := productionCheck(t, pool, parent)
			if stacked && (check == nil || !check.Open() || check.Number != 42 || check.MergeSHA != "merge-42") {
				t.Fatalf("production check of %s = %+v, want open on #42's merge into main", parent, check)
			}
			if !stacked && check != nil {
				t.Fatalf("%s closed without a merge, but a production check opened: %+v", parent, check)
			}
		})
	}
}

// A keep carries a wait through a hop its base made while the child was not done. ACME-1 merges
// #43 into legion/ACME-0 and closes, and holds a person's todo; under it ACME-0's #42 merges
// legion/ACME-0 into legion/ACME-2, the branch of the sibling ACME-2, whose #50 then merges
// legion/ACME-2 into main. A person's triage keeps ACME-1 closed, and its check opens on #50. In
// hop_after_another_pull_request_on_its_branch, #47 opens from ACME-1's branch into main under the
// todo and ranks before the stacked #43. In a_merged_row_with_no_base_on_the_hop, the record also
// holds ACME-2's #51 merged from legion/ACME-2 with no base, between #42's merge and #50's, which no
// live merge carries from, so neither does the keep's walk. In
// a_merged_row_with_no_base_first_on_the_hop, that row is ACME-2's #49, recorded as its own merge,
// so it ranks as its pull request on legion/ACME-2, and #50 merges only after the keep: the keep
// leaves the wait on legion/ACME-2 after #42's merge, and #50 then carries it. The faults it
// catches are a keep that finds the wait's path by the child's ranked pull request, and a walk that
// stops at a row with no base.
func TestAKeptChildIsCarriedThroughAHopUnderItsTodo(t *testing.T) {
	t.Parallel()
	const root, child, sibling, repo, base, hop = "ACME-0", "ACME-1", "ACME-2", "acme/widgets", "legion/ACME-0", "legion/ACME-2"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{"hop", "hop_after_another_pull_request_on_its_branch", "a_merged_row_with_no_base_on_the_hop",
		"a_merged_row_with_no_base_first_on_the_hop"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, apply := stackedJoinTree(t)
			seedAt(t, pool, record.Issue{Key: sibling, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "sibling", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "C"}, phase.Implementing)
			seedPR(t, pool, record.PullRequest{Issue: sibling, Repo: repo, Number: 50, Branch: hop, Base: "main", HeadSHA: "head-50", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 42, Branch: base, Base: hop, HeadSHA: "head-42", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: base, HeadSHA: "head", State: record.PullRequestOpen})
			mergeChildAndClose(t, pool, apply, base, childAt)
			todo := storedIssue(t, pool, child)
			todo.Status, todo.DispatchStatus, todo.LastDispatchSeq = "todo", "todo", 3
			seedIssue(t, pool, todo)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, err := record.NewStore().QueueMergeRead(t.Context(), tx, record.MergeRead{Issue: child, Generation: todo.Generation,
					Requester: record.RequesterPerson, Request: "Do more.", Person: "person-1"}, childAt.Add(time.Minute))
				return err
			})
			if name == "hop_after_another_pull_request_on_its_branch" {
				apply("child-second-open", intake.PullRequestOpened{Repo: repo, Number: 47, Branch: "legion/ACME-1",
					Base: "main", HeadSHA: "head-47", UpdatedAt: childAt.Add(90 * time.Second)})
				seedRecord(t, pool, func(tx pgx.Tx) error {
					own, err := record.NewStore().MergePullRequestRow(t.Context(), tx, child)
					if err != nil {
						return err
					}
					if own == nil || own.Number != 47 || own.State != record.PullRequestOpen {
						t.Fatalf("%s's ranked pull request = %+v, want the open #47", child, own)
					}
					return nil
				})
			}
			apply("root-merged-into-sibling", intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head-42", MergeSHA: "merge-42", Base: hop,
				MergedAt: childAt.Add(2 * time.Minute)})
			switch name {
			case "a_merged_row_with_no_base_on_the_hop":
				seedPR(t, pool, record.PullRequest{Issue: sibling, Repo: repo, Number: 51, Branch: hop, HeadSHA: "head-51", State: record.PullRequestMerged,
					MergeSHA: "merge-51", MergedAt: childAt.Add(150 * time.Second)})
			case "a_merged_row_with_no_base_first_on_the_hop":
				seedPR(t, pool, record.PullRequest{Issue: sibling, Repo: repo, Number: 49, Branch: hop, HeadSHA: "head-49", State: record.PullRequestMerged,
					MergeSHA: "merge-49", MergedAt: childAt.Add(150 * time.Second), MergedAsOwn: true})
				seedRecord(t, pool, func(tx pgx.Tx) error {
					own, err := record.NewStore().PullRequestRowOnBranch(t.Context(), tx, sibling, hop)
					if err != nil {
						return err
					}
					if own == nil || own.Number != 49 || own.Base != "" || own.State != record.PullRequestMerged {
						t.Fatalf("premise: %s's own pull request on %s = %+v, want the merged #49 with no base", sibling, hop, own)
					}
					return nil
				})
			}
			late := name == "a_merged_row_with_no_base_first_on_the_hop"
			mergeHop := func() {
				apply("sibling-merged", intake.PullRequestMerged{Repo: repo, Number: 50, HeadSHA: "head-50", MergeSHA: "merge-50", Base: "main",
					MergedAt: childAt.Add(3 * time.Minute)})
			}
			if !late {
				mergeHop()
			}
			if check := productionCheck(t, pool, child); check != nil {
				t.Fatalf("production check of %s under its todo = %+v, want none: a merge carries no wait of an issue not closed as done", child, check)
			}
			apply("person-triage-4", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 4, Type: "issue.updated",
				Status: "triage", Title: "child", Parent: root, Rank: "B", PersonActor: "person-1"})
			if kept := storedIssue(t, pool, child); kept.Phase != phase.Done || kept.Status != record.DoneStatus {
				t.Fatalf("%s after the person's triage stands at %s, %q, want kept closed at done", child, kept.Phase, kept.Status)
			}
			if late {
				assertWaitOfNumber(t, pool, child, 43, hop, childAt.Add(2*time.Minute))
				mergeHop()
			}
			if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.Number != 50 {
				t.Errorf("production check of %s after the person's triage = %+v, want open on #50, the merge of %s into main", child, check, hop)
			}
		})
	}
}

// A wait that stands on its parent's branch through the parent's own join is carried by that
// branch's later merge into main, whenever the child returns to done, as when the child closed
// first. ACME-1 merges #43 into legion/ACME-0, its parent's own branch; ACME-0 merges that branch
// into its own join branch (#42, a minute later) and then into main (#45, two minutes later). Each
// case ends with ACME-1's check open on #45:
//   - close_first: ACME-1 closes before both merges; #45's merge carries the wait as it lands.
//   - close_after_both: ACME-1 closes after both merges; its close finds #45 already merged.
//   - todo_before_join_then_triage: ACME-1 closes and holds a person's todo before both merges,
//     and a person's triage keeps it closed after them.
//   - join_before_todo_then_triage: as above, with the todo after #42 and before #45.
//
// The fault it catches is a walk that stops at the parent's own join (stackedMergePath), so no
// check opens on #45 though #45 merged the branch the change is on.
func TestAWaitThroughItsParentsOwnJoinIsCarriedByTheLaterMergeIntoMain(t *testing.T) {
	t.Parallel()
	const root, child, repo, base = "ACME-0", "ACME-1", "acme/widgets", "legion/ACME-0"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{"close_first", "close_after_both", "todo_before_join_then_triage", "join_before_todo_then_triage"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, apply := stackedJoinTree(t)
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 42, Branch: base, Base: base + claim.JoinBranchSuffix, HeadSHA: "head", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: base, HeadSHA: "head", State: record.PullRequestOpen})
			join := func() {
				apply("root-joined", intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head", MergeSHA: "merge-42",
					Base: base + claim.JoinBranchSuffix, MergedAt: childAt.Add(time.Minute)})
			}
			reland := func() {
				seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: base, Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
				apply("root-relanded", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main",
					MergedAt: childAt.Add(2 * time.Minute)})
			}
			closeChild := func() {
				apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
					Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B", ActorSession: "session-" + root})
				closed := storedIssue(t, pool, child)
				// The admission stub does not record the Dispatch observation.
				closed.Status, closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, record.DoneStatus, 2
				seedIssue(t, pool, closed)
			}
			todo := func() {
				held := storedIssue(t, pool, child)
				held.Status, held.DispatchStatus, held.LastDispatchSeq = "todo", "todo", 3
				seedIssue(t, pool, held)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					_, err := record.NewStore().QueueMergeRead(t.Context(), tx, record.MergeRead{Issue: child, Generation: held.Generation,
						Requester: record.RequesterPerson, Request: "Do more.", Person: "person-1"}, childAt.Add(90*time.Second))
					return err
				})
			}
			triage := func() {
				apply("person-triage-4", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 4, Type: "issue.updated",
					Status: "triage", Title: "child", Parent: root, Rank: "B", PersonActor: "person-1"})
				if kept := storedIssue(t, pool, child); kept.Phase != phase.Done || kept.Status != record.DoneStatus {
					t.Fatalf("%s after the triage stands at %s, %q, want kept closed at done", child, kept.Phase, kept.Status)
				}
			}
			apply("child-merged", intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: base, MergedAt: childAt})
			switch name {
			case "close_first":
				closeChild()
				join()
				reland()
			case "close_after_both":
				join()
				reland()
				closeChild()
			case "todo_before_join_then_triage":
				closeChild()
				todo()
				join()
				reland()
				triage()
			case "join_before_todo_then_triage":
				closeChild()
				join()
				todo()
				reland()
				triage()
			}
			if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.Number != 45 {
				t.Errorf("production check of %s = %+v, want open on #45, the merge of %s into main", child, check, base)
			}
		})
	}
}

// A keep carries a wait, or asks its read, only by a merge in the waiting issue's repository.
// ACME-1 merges #43 in acme/widgets and closes, and holds a person's todo. ACME-0's repository is
// then corrected to acme/other, where its #42 merges a branch named legion/ACME-0 into main, and a
// person's triage keeps ACME-1 closed. #42 holds nothing of ACME-1's change, so the wait stands, no
// check opens and nobody is told. In another_repository ACME-1 waits on legion/ACME-0 itself; in
// another_repository_needed_branch it waits on legion/ACME-0.b, a branch of a task that z, the task
// that merges, needs, and #42 is z's merge, whose read would compare commits of another repository.
// The control, same_repository, has no correction and opens the check on #42. The fault it catches
// is a carry or a read by a merge the name of a branch alone matches.
func TestAKeptChildIsCarriedOnlyByAMergeInItsRepository(t *testing.T) {
	t.Parallel()
	const root, child = "ACME-0", "ACME-1"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, base string
		planned    bool
	}{
		{name: "another_repository", base: "legion/ACME-0"},
		{name: "another_repository_needed_branch", base: "legion/ACME-0.b", planned: true},
		{name: "same_repository", base: "legion/ACME-0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var tasks []planTask
			if tc.planned {
				tasks = []planTask{
					{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-b"}, state: record.TaskDone},
					{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: []string{"b"},
						state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}},
				}
			}
			pool, apply := stackedJoinTree(t, tasks...)
			if tc.planned {
				seedTaskBranch(t, pool, root, "b", tc.base)
				seedTaskBranch(t, pool, root, "z", claim.IssueBranch(root))
			}
			repo := "acme/widgets"
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: tc.base, HeadSHA: "head", State: record.PullRequestOpen})
			mergeChildAndClose(t, pool, apply, tc.base, childAt)
			todo := storedIssue(t, pool, child)
			todo.Status, todo.DispatchStatus, todo.LastDispatchSeq = "todo", "todo", 3
			seedIssue(t, pool, todo)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, err := record.NewStore().QueueMergeRead(t.Context(), tx, record.MergeRead{Issue: child, Generation: todo.Generation,
					Requester: record.RequesterPerson, Request: "Do more.", Person: "person-1"}, childAt.Add(time.Minute))
				return err
			})
			another := tc.name != "same_repository"
			if another {
				repo = "acme/other"
				parent := storedIssue(t, pool, root)
				apply("parent-repository-corrected", readAt(intake.DispatchIssue{Key: root, Seq: parent.LastDispatchSeq + 1,
					Type: "issue.updated", Status: parent.Status, ResolvedRepo: repo, Title: parent.Title, Rank: parent.Rank}, repo, "main"))
				if corrected := storedIssue(t, pool, root); corrected.GitHubRepo != repo {
					t.Fatalf("%s's repository after the correction = %s, want %s", root, corrected.GitHubRepo, repo)
				}
			}
			told := len(noticesOf(t, pool, child, record.PRMergedIntoBaseNotice))
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 42, Branch: claim.IssueBranch(root), Base: "main", HeadSHA: "head-42", State: record.PullRequestOpen})
			apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head-42", MergeSHA: "merge-42", Base: "main", MergedAt: childAt.Add(2 * time.Minute)})
			apply("person-triage-4", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
				Status: "triage", Title: "child", Parent: root, Rank: "B", PersonActor: "person-1"})
			if kept := storedIssue(t, pool, child); kept.Phase != phase.Done || kept.Status != record.DoneStatus {
				t.Fatalf("%s after the person's triage stands at %s, %q, want kept closed at done", child, kept.Phase, kept.Status)
			}
			check := productionCheck(t, pool, child)
			if !another {
				if check == nil || !check.Open() || check.Number != 42 {
					t.Errorf("production check of %s = %+v, want open on #42", child, check)
				}
				return
			}
			if check != nil {
				t.Errorf("production check of %s = %+v, want none: #42 merged in %s, not in %s's repository", child, check, repo, child)
			}
			if got := len(noticesOf(t, pool, child, record.PRMergedIntoBaseNotice)); got != told {
				t.Errorf("pr-merged-into-base notices of %s = %d, want %d: no merge in its repository decided its wait", child, got, told)
			}
			if rows := issueOutboxOf(t, pool, child, string(record.OutboxKindStackedCarryRead)); len(rows) != 0 {
				t.Errorf("stacked carry reads of %s = %d, want none: #42 is in %s", child, len(rows), repo)
			}
			assertWaitOfNumber(t, pool, child, 43, tc.base, childAt)
		})
	}
}

// A wait on a needed task's branch that stands through that branch's merge into its own join is
// carried by a later merge of that branch into main at a return to done after both merges, as it is
// when the child closed first. ACME-0's plan: z, the task that merges, on legion/ACME-0, needs b on
// legion/ACME-0.b, which needs a and c, so b's #44 is based on legion/ACME-0.b.join. ACME-1 merges
// #43 into legion/ACME-0.b. #44 merges into legion/ACME-0.b.join a minute later, and #46, a pull
// request of legion/ACME-0.b outside the plan, merges it into main two minutes later. z's #45 never
// merges. Each case wants ACME-1's check open on #46:
//   - control_close_first: ACME-1 closes first, so #46's own event carries the wait.
//   - close_after_both: ACME-1 closes after #44 and #46.
//   - close_after_both_in_one_second: the same, with #46 in #44's second.
//   - todo_across_both_then_triage: ACME-1 closes, holds a person's todo across #44 and #46, and a
//     person's triage keeps it closed.
//
// The fault it catches is a walk that stops at #44's own join (stackedMergePath), so no check opens
// on #46, which carried the change into main.
func TestAMergeOfANeededBranchAfterItsOwnJoinCarriesALaterReturnToDone(t *testing.T) {
	t.Parallel()
	const root, child, repo, task = "ACME-0", "ACME-1", "acme/widgets", "legion/ACME-0.b"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{"control_close_first", "close_after_both", "close_after_both_in_one_second", "todo_across_both_then_triage"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, apply := stackedJoinTree(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-a"}, state: record.TaskDone},
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-c"}, state: record.TaskDone},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-b"}, needs: []string{"a", "c"}, state: record.TaskDone},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: []string{"b"},
					state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
			for id, branch := range map[string]string{"a": "legion/ACME-0.a", "c": "legion/ACME-0.c", "b": task, "z": claim.IssueBranch(root)} {
				seedTaskBranch(t, pool, root, id, branch)
			}
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 44, Branch: task, Base: task + claim.JoinBranchSuffix, HeadSHA: "head-44", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: claim.IssueBranch(root), Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: task, HeadSHA: "head", State: record.PullRequestOpen})
			join := func() {
				apply("task-head-joined", intake.PullRequestMerged{Repo: repo, Number: 44, HeadSHA: "head-44", MergeSHA: "merge-44",
					Base: task + claim.JoinBranchSuffix, MergedAt: childAt.Add(time.Minute)})
			}
			landAt := childAt.Add(2 * time.Minute)
			if name == "close_after_both_in_one_second" {
				landAt = childAt.Add(time.Minute)
			}
			land := func() {
				seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 46, Branch: task, Base: "main", HeadSHA: "head-46", State: record.PullRequestOpen})
				apply("task-merged-into-main", intake.PullRequestMerged{Repo: repo, Number: 46, HeadSHA: "head-46", MergeSHA: "merge-46", Base: "main",
					MergedAt: landAt})
			}
			closeChild := func() {
				apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
					Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B", ActorSession: "session-" + root})
				closed := storedIssue(t, pool, child)
				// The admission stub does not record the Dispatch observation.
				closed.Status, closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, record.DoneStatus, 2
				seedIssue(t, pool, closed)
			}
			apply("child-merged", intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: task, MergedAt: childAt})
			switch name {
			case "control_close_first":
				closeChild()
				join()
				land()
			case "close_after_both", "close_after_both_in_one_second":
				join()
				land()
				closeChild()
			case "todo_across_both_then_triage":
				closeChild()
				todo := storedIssue(t, pool, child)
				todo.Status, todo.DispatchStatus, todo.LastDispatchSeq = "todo", "todo", 3
				seedIssue(t, pool, todo)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					_, err := record.NewStore().QueueMergeRead(t.Context(), tx, record.MergeRead{Issue: child, Generation: todo.Generation,
						Requester: record.RequesterPerson, Request: "Do more.", Person: "person-1"}, childAt.Add(30*time.Second))
					return err
				})
				join()
				land()
				apply("person-triage-4", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 4, Type: "issue.updated",
					Status: "triage", Title: "child", Parent: root, Rank: "B", PersonActor: "person-1"})
				if kept := storedIssue(t, pool, child); kept.Phase != phase.Done || kept.Status != record.DoneStatus {
					t.Fatalf("%s after the person's triage stands at %s, %q, want kept closed at done", child, kept.Phase, kept.Status)
				}
			}
			if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.Number != 46 {
				t.Errorf("production check of %s = %+v, want open on #46, the merge of %s into main", child, check, task)
			}
		})
	}
}

// assertNotShown holds that issue's production check did not open (check is nil), that the wait of
// its pull request number still stands on base after after, so a later merge of base can carry it,
// and that its architect was told once more than told notices before, in a pr-merged-into-base
// notice that names base and does not say that no check waits. It answers that notice's reason.
func assertNotShown(t *testing.T, pool *pgxpool.Pool, issue string, number int, base string, after time.Time, told int, check *record.ProductionCheck) string {
	t.Helper()
	if check != nil {
		t.Errorf("production check of %s after #45 merged into main = %+v, want none", issue, check)
	}
	assertWaitOfNumber(t, pool, issue, number, base, after)
	notices := noticesOf(t, pool, issue, record.PRMergedIntoBaseNotice)
	if len(notices) != told+1 {
		t.Fatalf("%s's %s notices after #45 merged into main = %+v, want one more than the %d before", issue, record.PRMergedIntoBaseNotice, notices, told)
	}
	reason := notices[len(notices)-1].Reason
	if !strings.Contains(reason, "is not shown to hold it") || !strings.Contains(reason, "The production check waits for `"+base+"`") {
		t.Errorf("the notice of %s's wait = %q, want it to say the merge is not shown to hold the change and that the check waits for %s", issue, reason, base)
	}
	if strings.Contains(reason, "No production check opens or waits") {
		t.Errorf("the notice of %s's wait = %q, want no sentence saying no check waits: the wait stands", issue, reason)
	}
	return reason
}

// A keep carries no wait left on a pull request of a repository the child has since moved from.
// ACME-1 merges #43 into legion/ACME-0 in acme/widgets, closes and holds a person's todo; both
// ACME-0 and ACME-1 are then corrected to acme/other, where ACME-0's #42 merges a branch of the same
// name into main, and a person's triage keeps ACME-1 closed. #42 holds nothing of #43's change, so
// no check opens. The fault it catches is a keep that reads the child's waits in every repository.
func TestAKeepDoesNotCarryAWaitLeftInAnotherRepository(t *testing.T) {
	t.Parallel()
	const root, child, from, to, base = "ACME-0", "ACME-1", "acme/widgets", "acme/other", "legion/ACME-0"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	pool, apply := stackedJoinTree(t)
	seedPR(t, pool, record.PullRequest{Issue: child, Repo: from, Number: 43, Branch: "legion/ACME-1", Base: base, HeadSHA: "head", State: record.PullRequestOpen})
	mergeChildAndClose(t, pool, apply, base, childAt)
	todo := storedIssue(t, pool, child)
	todo.Status, todo.DispatchStatus, todo.LastDispatchSeq = "todo", "todo", 3
	seedIssue(t, pool, todo)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().QueueMergeRead(t.Context(), tx, record.MergeRead{Issue: child, Generation: todo.Generation,
			Requester: record.RequesterPerson, Request: "Do more.", Person: "person-1"}, childAt.Add(time.Minute))
		return err
	})
	for _, item := range []struct{ key, parent string }{{root, ""}, {child, root}} {
		key := item.key
		before := storedIssue(t, pool, key)
		apply("repository-corrected-"+key, readAt(intake.DispatchIssue{Key: key, Seq: before.LastDispatchSeq + 1,
			Type: "issue.updated", Status: before.Status, ResolvedRepo: to, Title: before.Title, Rank: before.Rank, Parent: item.parent}, to, "main"))
		if corrected := storedIssue(t, pool, key); corrected.GitHubRepo != to {
			t.Fatalf("%s's repository after correction = %s, want %s", key, corrected.GitHubRepo, to)
		}
	}
	assertWaitOfNumber(t, pool, child, 43, base, childAt)
	seedPR(t, pool, record.PullRequest{Issue: root, Repo: to, Number: 42, Branch: base, Base: "main", HeadSHA: "head-42", State: record.PullRequestOpen})
	apply("root-merged", intake.PullRequestMerged{Repo: to, Number: 42, HeadSHA: "head-42", MergeSHA: "merge-42", Base: "main", MergedAt: childAt.Add(2 * time.Minute)})
	if check := productionCheck(t, pool, child); check != nil {
		t.Fatalf("production check under the todo = %+v, want none", check)
	}
	apply("person-triage-5", intake.DispatchIssue{Key: child, ResolvedRepo: to, Seq: 5, Type: "issue.updated",
		Status: "triage", Title: "child", Parent: root, Rank: "B", PersonActor: "person-1"})
	if kept := storedIssue(t, pool, child); kept.Phase != phase.Done || kept.Status != record.DoneStatus || kept.GitHubRepo != to {
		t.Fatalf("after triage: %s/%s on %s, want done on %s", kept.Phase, kept.Status, kept.GitHubRepo, to)
	}
	if check := productionCheck(t, pool, child); check != nil {
		t.Errorf("production check of %s = %+v, want none: #43's wait is on %s but #42 merged on %s", child, check, from, to)
	}
	assertWaitOfNumber(t, pool, child, 43, base, childAt)
}

// planAttests is whether the plan of key at generation 1 records task attestations.
func planAttests(t *testing.T, pool *pgxpool.Pool, key string) bool {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin a read of the plan of %s: %v", key, err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	stored, err := record.NewStore().Plan(t.Context(), tx, key, 1)
	if err != nil || stored == nil {
		t.Fatalf("read the plan of %s = %v, %v", key, stored, err)
	}
	return stored.TaskAttestations
}

// A keep reads a wait on a pull request row kept under the other name of the issue's
// configured rename (acme-old/widgets → acme-new/widgets), as live carry does. The record writes
// each row of an issue's own repository under the issue's spelling (issueNameOf), so only a row
// recorded before that rule is under the other name; the test makes one by rewriting #43's
// repository after the close. ACME-0 and ACME-1 are on acme-old/widgets. ACME-1 merges #43 into
// legion/ACME-0 and closes; #43's row is then kept under acme-new/widgets; ACME-0's #42 merges
// legion/ACME-0 into main, live or under ACME-1's todo that a triage keeps. Want the check open on
// #42. A premise holds #43 under acme-new/widgets and the issue on acme-old/widgets at the keep.
// The fault it catches is a keep that reads the child's waits under its repository's current name
// alone.
func TestAKeepReadsAWaitOnARowKeptUnderTheRenamedName(t *testing.T) {
	t.Parallel()
	const root, child, oldName, newName, base = "ACME-0", "ACME-1", "acme-old/widgets", "acme-new/widgets", "legion/ACME-0"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{"live", "during_todo_then_keep"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := New(record.NewStore(), Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleTester,
				ProductionCheckBound: checkBound, RepositoryRenames: ghrepo.MustRenames(ghrepo.MustRename(oldName, newName))}, nil, testCore)
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				if result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "keep-renamed", id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
					t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
				}
			}
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: oldName, GitHubRepo: oldName,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
			seedAt(t, pool, record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: oldName, GitHubRepo: oldName,
				DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}, phase.Merging)
			seedStackedArchitects(t, pool, root, child)
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: oldName, Number: 42, Branch: base, Base: "main", HeadSHA: "head-42", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: oldName, Number: 43, Branch: "legion/ACME-1", Base: base, HeadSHA: "head", State: record.PullRequestOpen})
			apply("child-merged", intake.PullRequestMerged{Repo: oldName, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: base, MergedAt: childAt})
			apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: oldName, Seq: 2, Type: "issue.closed",
				Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B", ActorSession: "session-" + root})
			closed := storedIssue(t, pool, child)
			closed.Status, closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, record.DoneStatus, 2
			seedIssue(t, pool, closed)
			assertWaitOf(t, pool, child, base, childAt)
			if _, err := pool.Exec(t.Context(), `update pull_requests set repo = $1 where issue = $2 and number = 43`, newName, child); err != nil {
				t.Fatalf("keep #43 under %s: %v", newName, err)
			}
			if name != "live" {
				todo := storedIssue(t, pool, child)
				todo.Status, todo.DispatchStatus, todo.LastDispatchSeq = "todo", "todo", 3
				seedIssue(t, pool, todo)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					_, err := record.NewStore().QueueMergeRead(t.Context(), tx, record.MergeRead{Issue: child, Generation: todo.Generation,
						Requester: record.RequesterPerson, Request: "Do more.", Person: "person-1"}, childAt.Add(time.Minute))
					return err
				})
			}
			apply("root-merged", intake.PullRequestMerged{Repo: oldName, Number: 42, HeadSHA: "head-42", MergeSHA: "merge-42", Base: "main", MergedAt: childAt.Add(2 * time.Minute)})
			if name != "live" {
				if check := productionCheck(t, pool, child); check != nil {
					t.Fatalf("production check of %s under its todo = %+v, want none", child, check)
				}
				var rowRepo, waitBase string
				if err := pool.QueryRow(t.Context(), `select repo, stacked_check_base from pull_requests where issue = $1 and number = 43`, child).Scan(&rowRepo, &waitBase); err != nil {
					t.Fatalf("read #43: %v", err)
				}
				if issueRepo := storedIssue(t, pool, child).GitHubRepo; issueRepo != oldName || rowRepo != newName || waitBase != base {
					t.Fatalf("premise: %s on %q, #43 under %q waiting on %q; want %s, %s, %s", child, issueRepo, rowRepo, waitBase, oldName, newName, base)
				}
				apply("person-triage-4", intake.DispatchIssue{Key: child, ResolvedRepo: oldName, Seq: 4, Type: "issue.updated",
					Status: "triage", Title: "child", Parent: root, Rank: "B", PersonActor: "person-1"})
				if kept := storedIssue(t, pool, child); kept.Phase != phase.Done || kept.Status != record.DoneStatus {
					t.Fatalf("%s after the person's triage stands at %s, %q, want kept closed at done", child, kept.Phase, kept.Status)
				}
			}
			if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.Number != 42 {
				t.Errorf("production check of %s = %+v, want open on #42", child, check)
			}
		})
	}
}
