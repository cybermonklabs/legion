package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A change merged into another issue's join branch (claim.JoinBranchSuffix) does not reach its
// task's branch on its own: the daemon's task_branch row makes a join branch and merges it into its
// task's branch in one run, and nothing Legion records merges the join again unless the task's join
// row runs again (daemon's TestAMergeIntoAJoinBranchAfterItsFoldStaysOnTheJoin), so no merge
// Legion records carries the change to the default branch. ACME-1, a child of ACME-0, merges its
// own #43 into ACME-0's join branch legion/ACME-0.join, directly or through the branch of ACME-2,
// whose #44 merges into that join branch before or after a person closes ACME-1. The merge is
// ACME-1's own, so it waits in verifying until that close. Each case leaves no production check and
// no wait, after ACME-1's close and after ACME-0's #42 merges legion/ACME-0 into main, and tells
// ACME-1's architect, in pr-merged-into-base, that the change is on the join branch, naming the
// pull request that merged into it. The control is the same merge into legion/ACME-0 itself, whose
// wait ends with #42's merge, which opens the check.
//
// The fault it catches is a reading of the join branch as the branch it is merged into, under which
// the check waits for legion/ACME-0 and opens on #42's merge, which does not hold the change.
func TestAMergeIntoAnotherIssuesJoinBranchIsStrandedThere(t *testing.T) {
	t.Parallel()
	const root, child, middle = "ACME-0", "ACME-1", "ACME-2"
	const repo, base, middleBranch = "acme/widgets", "legion/ACME-0", "legion/ACME-2"
	join := base + claim.JoinBranchSuffix
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		// into is the base #43 merges into; through says ACME-2's #44 carries it from there into
		// join, before ACME-1's close (beforeClose) or after it.
		into        string
		through     bool
		beforeClose bool
		// stranded is the pull request the notice names as merged into join; "" for the control.
		stranded string
	}{
		{name: "into_the_join_branch", into: join, stranded: "#43"},
		{name: "through_a_base_merged_into_the_join_branch_before_the_close", into: middleBranch, through: true, beforeClose: true, stranded: "acme/widgets#44"},
		{name: "through_a_base_merged_into_the_join_branch_after_the_close", into: middleBranch, through: true, stranded: "acme/widgets#44"},
		{name: "into_the_task_branch_itself", into: base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			cfg := Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(),
				ProductionCheckRole: claim.RoleTester, ProductionCheckBound: checkBound}
			engine := New(record.NewStore(), cfg, nil, testCore)
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				if result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "stacked-join", id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
					t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
				}
			}
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
			issue := record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}
			seedAt(t, pool, issue, phase.Merging)
			seedStackedArchitects(t, pool, root, child)
			seedPull := func(key, branch, into string, number int) {
				t.Helper()
				seedPR(t, pool, record.PullRequest{Issue: key, Repo: repo, Number: number, Branch: branch, Base: into,
					HeadSHA: "head", State: record.PullRequestOpen})
			}
			seedPull(root, base, "main", 42)
			if tc.through {
				seedAt(t, pool, record.Issue{Key: middle, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
					DefaultBranch: "main", Title: "middle", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "C"}, phase.Implementing)
				seedPull(middle, middleBranch, join, 44)
			}
			seedPull(child, "legion/ACME-1", tc.into, 43)
			observe := func(when string) {
				t.Helper()
				if pr := storedPullRequest(t, pool, repo, 43); pr != nil {
					t.Logf("%s: #43 %s into %s, MergedIntoIssueBase %t", when, pr.State, pr.Base, pr.MergedIntoIssueBase)
				}
				stored := storedIssue(t, pool, child)
				t.Logf("%s: %s phase %s, merge snapshot %+v", when, child, stored.Phase, stored.Merge)
				var wait string
				var after *time.Time
				if err := pool.QueryRow(t.Context(), `select stacked_check_base, stacked_check_after from pull_requests where issue = $1 and number = 43`, child).Scan(&wait, &after); err != nil {
					t.Fatalf("read %s's wait: %v", child, err)
				}
				t.Logf("%s: %s's wait %q after %v", when, child, wait, after)
				t.Logf("%s: %s's production check %+v", when, child, productionCheck(t, pool, child))
				for _, notice := range noticesOf(t, pool, child, record.PRMergedIntoBaseNotice) {
					t.Logf("%s: %s notice %s: %s", when, child, notice.Kind, notice.Reason)
				}
			}
			closeChild := func() {
				t.Helper()
				apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
					Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B", PersonActor: "a-person"})
				closed := storedIssue(t, pool, child)
				if closed.Phase != phase.Done {
					t.Errorf("child phase after close = %s, want done", closed.Phase)
				}
				// The admission stub does not record the Dispatch observation.
				closed.Status, closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, record.DoneStatus, 2
				seedIssue(t, pool, closed)
			}
			mergeMiddle := func() {
				t.Helper()
				apply("middle-merged", intake.PullRequestMerged{Repo: repo, Number: 44, HeadSHA: "head", MergeSHA: "merge-44", Base: join,
					MergedAt: childAt.Add(time.Minute)})
			}

			apply("child-merged", intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: tc.into, MergedAt: childAt})
			observe("after #43's merge")
			if pr := storedPullRequest(t, pool, repo, 43); pr == nil || pr.State != record.PullRequestMerged || !pr.MergedIntoIssueBase {
				t.Errorf("#43 after its merge into %s = %+v, want it merged into another issue's branch", tc.into, pr)
			}
			if got := storedIssue(t, pool, child).Phase; got != phase.Verifying {
				t.Errorf("%s phase after #43's merge into %s = %s, want %s: the merge is the child's", child, tc.into, got, phase.Verifying)
			}
			if tc.through && tc.beforeClose {
				mergeMiddle()
			}
			closeChild()
			observe("after the close")
			if tc.through && !tc.beforeClose {
				if got := storedIssue(t, pool, child); got.Phase == phase.Done {
					assertWaitOf(t, pool, child, middleBranch, childAt)
				}
				mergeMiddle()
				observe("after #44's merge into " + join)
			}
			if tc.stranded == "" {
				assertWaitOf(t, pool, child, base, childAt)
			} else {
				assertWaitOf(t, pool, child, "", time.Time{})
				if check := productionCheck(t, pool, child); check != nil {
					t.Errorf("production check of %s before %s merges = %+v, want none", child, base, check)
				}
			}
			apply("base-merged", intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head", MergeSHA: "merge-42", Base: "main",
				MergedAt: childAt.Add(2 * time.Minute)})
			observe("after #42's merge into main")
			check := productionCheck(t, pool, child)
			if tc.stranded == "" {
				if check == nil || !check.Open() || check.Number != 42 || check.MergeSHA != "merge-42" {
					t.Errorf("production check of %s after #42 merged = %+v, want open on #42's merge-42", child, check)
				}
				return
			}
			if check != nil {
				t.Errorf("production check of %s after #42 merged = %+v, want none: #42's merge does not hold the change on %s", child, check, join)
			}
			assertWaitOf(t, pool, child, "", time.Time{})
			notices := noticesOf(t, pool, child, record.PRMergedIntoBaseNotice)
			stranded := slices.IndexFunc(notices, func(notice record.Notice) bool {
				if tc.into == join {
					return strings.Contains(notice.Reason, tc.stranded) &&
						strings.Contains(notice.Reason, "A join run must first carry the change from `"+join+"` to `"+base+"`") &&
						strings.Contains(notice.Reason, "Its production check opens on that merge.") &&
						!strings.Contains(notice.Reason, "No production check opens or waits")
				}
				return strings.Contains(notice.Reason, "is on `"+join+"`") && strings.Contains(notice.Reason, tc.stranded) &&
					strings.Contains(notice.Reason, "No production check opens or waits")
			})
			if stranded < 0 {
				t.Errorf("%s's %s notices = %+v, want one that names %s and explains how the change reaches %s",
					child, record.PRMergedIntoBaseNotice, notices, tc.stranded, base)
			}
			for _, notice := range notices {
				for _, said := range []string{"only with the merge of `" + join + "`", "waits for `" + base + "`", "waits for `" + join + "`"} {
					if strings.Contains(notice.Reason, said) {
						t.Errorf("%s's notice %q says %q, want no claim that a merge carries the change from %s", child, notice.Reason, said, join)
					}
				}
			}
		})
	}
}

// assertWaitOf is assertStackedWait for #43 alone, with t.Errorf, so a run goes on to say what it
// saw next.
func assertWaitOf(t *testing.T, pool *pgxpool.Pool, issue, wantBase string, wantAfter time.Time) {
	t.Helper()
	var base string
	var after *time.Time
	if err := pool.QueryRow(t.Context(), `select stacked_check_base, stacked_check_after from pull_requests where issue = $1 and number = 43`, issue).Scan(&base, &after); err != nil {
		t.Fatalf("read %s's wait: %v", issue, err)
	}
	if (after == nil && wantAfter.IsZero() || after != nil && !wantAfter.IsZero() && after.Equal(wantAfter)) && base == wantBase {
		return
	}
	t.Errorf("%s's recorded wait = %q after %v, want %q after %s (zero means no wait)", issue, base, after, wantBase, wantAfter)
}
