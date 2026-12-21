package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Review probe 3 of #11337 at d670f1aa, kept. ACME-0's plan: z, the task that merges, on
// legion/ACME-0, needs b on legion/ACME-0.b. b is done and z stands at its merge place, so z's join
// took b before anything below. Only then does ACME-1, a child of ACME-0, merge #43 into
// legion/ACME-0.b and close: its change is on b's branch after z's join, so z's branch does not
// hold it, and z's #45, at head-45, merging legion/ACME-0 into main carries nothing of it. #45's
// merge asks GitHub whether head-45 holds merge-43 (readStackedCarry), the compare answers
// diverged (answerCarryReads, nothing held), and no production check of ACME-1 opens: its wait is
// spent and its architect is told once that Legion cannot confirm the change reached main
// (uncarriedWait). The control: the same child merged into z's own branch legion/ACME-0, which
// #45's merge carries with no read, opens its check on #45.
//
// The fault it catches is the merge of the task that merges carrying a wait on a needed task's
// branch whose change it does not hold, as at d670f1aa.
func TestReview11337ProbeNeededBranchAfterJoinIsNotCarried(t *testing.T) {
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
			assertUncarried(t, pool, child, told, check)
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
//     does not hold merge-43 (diverged): no check, the wait spent, one notice.
//   - legacy_plan: the plan records no task attestations (record.StoredPlan.TaskAttestations), so
//     no passed or joined head of b; #43 into b's branch before z's join, so head-45 holds
//     merge-43 (ahead): the check opens on #45.
//   - squash_merge: as legacy_plan, but GitHub squashed #45 into main, so its merge commit
//     squash-45 descends from no commit of z's branch and holds merge-43 by no ancestry; head-45
//     does (ahead), and the squash put head-45's tree on main: the check opens on #45.
//   - failed_read: #43 into b's branch, and the read of GitHub fails at its last attempt: no
//     check, the wait spent, one notice that names the failure.
//   - no_merge_commit: #43's merge into b's branch is recorded with no merge commit, so there is
//     nothing to compare: no read, no check, the wait spent, one notice.
//
// The fault it catches is a wait on another task's branch carried unread, or left to wait for a
// merge of a branch that never comes, as at d670f1aa, which carried every one of them.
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
	}{
		{name: "transitive_need", base: transitive, mergeSHA: "merge-43", read: true},
		{name: "legacy_plan", base: needed, mergeSHA: "merge-43", holds: map[string][]string{"head-45": {"merge-43"}}, read: true, opens: true},
		{name: "squash_merge", base: needed, mergeSHA: "merge-43", squash: true, holds: map[string][]string{"head-45": {"merge-43"}, "squash-45": {}}, read: true, opens: true},
		{name: "failed_read", base: needed, mergeSHA: "merge-43", holds: map[string][]string{"head-45": {"merge-43"}}, failed: "502 Bad Gateway", read: true},
		{name: "no_merge_commit", base: needed},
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
			notice := assertUncarried(t, pool, child, told, check)
			if tc.failed != "" && !strings.Contains(notice, tc.failed) {
				t.Errorf("the notice of the spent wait = %q, want it to name the failed read %q", notice, tc.failed)
			}
		})
	}
}

// assertUncarried holds that issue's production check did not open (check is nil), that its wait
// is spent, and that its architect was told once more than told notices before, in a
// pr-merged-into-base notice that ends the way the no-carrier case of stackedDefaultBranchClause
// does. It answers that notice's reason.
func assertUncarried(t *testing.T, pool *pgxpool.Pool, issue string, told int, check *record.ProductionCheck) string {
	t.Helper()
	if check != nil {
		t.Errorf("production check of %s after #45 merged into main = %+v, want none", issue, check)
	}
	assertWaitOf(t, pool, issue, "", time.Time{})
	notices := noticesOf(t, pool, issue, record.PRMergedIntoBaseNotice)
	if len(notices) != told+1 {
		t.Fatalf("%s's %s notices after #45 merged into main = %+v, want one more than the %d before", issue, record.PRMergedIntoBaseNotice, notices, told)
	}
	reason := notices[len(notices)-1].Reason
	if clause := stackedDefaultBranchClause("main", stackedCheckPath{}, true); !strings.Contains(reason, clause) {
		t.Errorf("the notice of %s's spent wait = %q, want it to carry %q", issue, reason, clause)
	}
	return reason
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
