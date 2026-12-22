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
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A merge into a join branch puts the change on no base of the issue, whose join branch it is or
// not, so its ending is noEndJoin (mergeEndingOf), and its notice tells the architect not to end
// the issue for it (joinMergeWords) and carries neither the words that end a child (endChildWords)
// nor those that end a root (endRootWords). The join branches are the issue's own
// (legion/ACME-1.join), its task's (legion/ACME-1.b.join) and another issue's
// (legion/ACME-0.join). A carried root's task in merging after such a merge ends by the same
// choice (writeCarriedPhase), so the root cases check mergeEndingOf's answer for each base. The
// controls are a merge onto another issue's branch that is no join branch (legion/ACME-0 for a
// child, legion/ACME-9 for a root), whose ending is endChild or endRoot and whose notice carries
// the words that end the issue.
//
// The fault it catches is a join merge that tells the architect to end the issue with done, as if
// another issue carried its change, while the change is on no base.
func TestAMergeIntoAJoinBranchTellsTheArchitectNotToEndTheIssue(t *testing.T) {
	t.Parallel()
	const child, repo = "ACME-1", "acme/widgets"
	for _, tc := range []struct {
		name string
		base string
		join bool
	}{
		{"own_join_branch", "legion/ACME-1.join", true},
		{"join_branch_of_an_own_task", "legion/ACME-1.b.join", true},
		{"another_issues_join_branch", "legion/ACME-0.join", true},
		{"control_another_issues_branch", "legion/ACME-0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, want := mergeEndingOf(tc.base, false), map[bool]mergeEnding{true: noEndJoin, false: endChild}[tc.join]; got != want {
				t.Errorf("mergeEndingOf(%s, a child) = %d, want %d", tc.base, got, want)
			}
			pool, engine := childInMergingOn(t, tc.base)
			merge := intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: tc.base,
				MergedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}
			if result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", "merged", merge, engine, admissionStub{}); err != nil || result.Refusal != nil {
				t.Fatalf("ApplyFact merged = %+v, %v", result.Refusal, err)
			}
			notices := noticesOf(t, pool, child, record.PRMergedIntoBaseNotice)
			if len(notices) != 1 {
				t.Fatalf("%s notices = %+v, want one %s notice", child, notices, record.PRMergedIntoBaseNotice)
			}
			assertStackedNoticeNames(t, notices[0], merge)
			ends, noEnd := strings.Contains(notices[0].Reason, endChildWords), strings.Contains(notices[0].Reason, joinMergeWords)
			if ends == tc.join || noEnd != tc.join {
				t.Errorf("notice of #43 merged into %s = %q: carries endChildWords %t, joinMergeWords %t; want %t, %t",
					tc.base, notices[0].Reason, ends, noEnd, !tc.join, tc.join)
			}
		})
	}

	root := record.Issue{Key: "ACME-0", Tree: "ACME-0", DefaultBranch: "main", Phase: phase.Merging}
	for _, tc := range []struct {
		name string
		base string
		want mergeEnding
	}{
		{"root_own_join_branch", "legion/ACME-0.join", noEndJoin},
		{"root_control_another_issues_branch", "legion/ACME-9", endRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := mergeEndingOf(tc.base, true); got != tc.want {
				t.Errorf("mergeEndingOf(%s, a root) = %d, want %d: the carried root's task in merging ends by that choice", tc.base, got, tc.want)
			}
			pr := record.PullRequest{Issue: root.Key, Repo: repo, Number: 42, Branch: "legion/ACME-0", Base: tc.base, State: record.PullRequestMerged,
				MergedIntoIssueBase: true}
			text := otherIssueBaseReason(root, &pr, stackedCheckPath{waitFor: pr.Branch}, false)
			ends, noEnd := strings.Contains(text, endRootWords), strings.Contains(text, joinMergeWords)
			if join := tc.want == noEndJoin; ends == join || noEnd != join {
				t.Errorf("the merge notice after #42 merged into %s = %q: carries endRootWords %t, joinMergeWords %t; want %t, %t",
					tc.base, text, ends, noEnd, !join, join)
			}
		})
	}
}

func TestStackedMergeAdviceUsesTheUnjoinedFormerRootsLifecycle(t *testing.T) {
	t.Parallel()
	issue := record.Issue{
		Key: "ACME-0", Tree: "ACME-0", Managing: "ACME-1", DefaultBranch: "main", Phase: phase.Merging,
	}
	for _, tc := range []struct {
		name            string
		moved           bool
		base, want, not string
	}{
		{"a new parent", true, "legion/ACME-1", record.EndChildRule, endRootWords},
		{"the same parent", false, "legion/ACME-1", endRootWords, record.EndChildRule},
		{"a join branch", true, "legion/ACME-1.join", joinMergeWords, record.EndChildRule},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := issue
			issue.ManagedAway = tc.moved
			pr := record.PullRequest{Issue: issue.Key, Number: 42, Branch: "legion/ACME-0", Base: tc.base}
			notice := otherIssueBaseReason(issue, &pr, stackedCheckPath{}, false)
			retro := retroStackedMergeTask(issue, Standing{phase: phase.Merging}, "legion/ACME-1/architect", tc.base)
			for surface, text := range map[string]string{"notice": notice, "retro": retro} {
				if !strings.Contains(text, tc.want) || strings.Contains(text, tc.not) {
					t.Errorf("%s ending = %q, want %q without %q", surface, text, tc.want, tc.not)
				}
			}
		})
	}
}

// The notice of a merge into the head's own join names the other join a later merge of that head
// stranded the change on, with and without production checks, and still tells the architect not to
// end the issue. The fault it catches is a notice that says no check opens without saying where the
// change is.
func TestAnOwnJoinMergeNoticeNamesTheJoinALaterMergeStrandedTheChangeOn(t *testing.T) {
	t.Parallel()
	const head = "legion/ACME-0.b"
	other := "legion/ACME-7" + claim.JoinBranchSuffix
	issue := record.Issue{Key: "ACME-1", Tree: "ACME-0", DefaultBranch: "main", Phase: phase.Merging}
	pr := record.PullRequest{Number: 44, Repo: "acme/widgets", Branch: head, Base: head + claim.JoinBranchSuffix, MergedIntoIssueBase: true}
	stranded := &record.PullRequest{Number: 46, Repo: "acme/widgets", Branch: head, Base: other, MergedIntoIssueBase: true}
	for _, checks := range []bool{false, true} {
		notice := otherIssueBaseReason(issue, &pr, stackedCheckPath{stranded: stranded}, checks)
		if !strings.Contains(notice, "`"+other+"`") || !strings.Contains(notice, "acme/widgets#46") {
			t.Errorf("the notice of #44's merge into its own join, checks %t = %q, want it to name %s and acme/widgets#46, where the change stays", checks, notice, other)
		}
		if !strings.Contains(notice, "do not end the issue") {
			t.Errorf("the notice of #44's merge into its own join, checks %t = %q, want it to say not to end the issue", checks, notice)
		}
	}
}

// A task's own pull request merged into the join branch record.StoredPlan.BaseOf gives it, as a
// task with two needs that is not the task that merges, re-asks the task's review round as any
// merge of its own pull request does (reaskRound): an approval at the merged head settles the
// round, and the task moves on from its review. LEGION-208's task b needs a and c, which are done,
// and z, the task that merges, needs b. b stands at its review with an approval of head-b, its
// reviewer's completion in, and its pull request #45 on legion/LEGION-208.b, based on
// legion/LEGION-208.b.join, holds a merge state that alone settles nothing (blocked). #45 merges
// into legion/LEGION-208.b.join: b leaves its reviewer's step, #45 is recorded as a merge into a
// branch that holds no merge of the issue (record.PullRequest.MergedIntoIssueBase), nothing closes,
// and the one notice of the merge tells the architect not to end the issue.
//
// The fault it catches is a merge into a join branch that re-asks the round only for a pull
// request the issue links, under which b's approval holds it in reviewing, as no read of a merged
// pull request's merge state ever comes.
func TestANonMergingTasksMergeIntoItsJoinBranchSettlesItsReviewRound(t *testing.T) {
	t.Parallel()
	const repo, branch, join = "sjawhar/legion", "legion/LEGION-208.b", "legion/LEGION-208.b.join"
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskDone},
		planTask{id: "b", steps: []string{"implementer", "reviewer", "tester"}, agents: []claim.Agent{"implementer-2", "reviewer-2", "tester-2"},
			needs: []string{"a", "c"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-4"}, needs: []string{"b"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "a", "legion/LEGION-208.a")
	seedTaskBranch(t, pool, root.Key, "c", "legion/LEGION-208.c")
	seedTaskBranch(t, pool, root.Key, "b", branch)
	seedTaskBranch(t, pool, root.Key, "z", claim.IssueBranch(root.Key))
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: 45, Branch: branch, Base: join,
		HeadSHA: "head-b", Failing: []string{}, Cancelled: []string{}, CheckRuns: []record.AttemptRun{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked})
	reviewer := agentClaim(t, root.Key, "reviewer-2")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewer, StepTask: "b", StepPlace: 2,
		Decision: &record.ReviewDecision{State: "approved", Head: "head-b"}, HandoffRecord: "review-b", HandoffVersion: 1, Summary: "reviewed"})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}, reviewer,
		record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Task: b. Phase: reviewing. Pull request: #45."}, stepClock, true)
	seedClaimSession(t, pool, reviewer, "ses-reviewer-2")
	if got := tasksOf(t, pool, engine, root.Key)["b"]; got.State != record.TaskRunning || got.Place != stepPlace(2) {
		t.Fatalf("premise: task b is %s at %+v, want running at its review", got.State, got.Place)
	}

	mustTake(t, "the merge of #45 into "+join, applyFacts(t, pool, engine)("merged-45",
		intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-b", MergeSHA: "merge-b", Base: join}))

	if got := tasksOf(t, pool, engine, root.Key)["b"]; got.State != record.TaskRunning || got.Place.Kind != record.PlaceStep || got.Place.Position <= 2 {
		t.Errorf("after #45 merged into %s task b is %s at %+v, want it running past its review: the approval of head-b settles the round", join, got.State, got.Place)
	}
	if pr := storedPullRequest(t, pool, repo, 45); pr == nil || pr.State != record.PullRequestMerged || !pr.MergedIntoIssueBase || pr.MergedAsOwn {
		t.Errorf("#45 after its merge into %s = %+v, want it merged into a branch that holds no merge of the issue, not as the task's own merge", join, pr)
	}
	if closes := pullRequestCloses(t, pool); len(closes) != 0 {
		t.Errorf("the rows that close pull requests after #45 merged into %s = %+v, want none", join, closes)
	}
	notices := noticesOf(t, pool, root.Key, record.PRMergedIntoBaseNotice)
	if len(notices) != 1 || strings.Contains(notices[0].Reason, endRootWords) || !strings.Contains(notices[0].Reason, joinMergeWords) {
		t.Errorf("%s notices after #45 merged into %s = %+v, want one that carries joinMergeWords and not endRootWords",
			root.Key, join, notices)
	}
}

// A merge into the join branch of the pull request's own head leaves the change on that head, so
// a production check waiting for the head keeps waiting, and a later merge of the head carries the
// change (stackedMergePath). ACME-1, a child of ACME-0, merges #43 into legion/ACME-0 and closes,
// so its production check waits for legion/ACME-0. ACME-0's own #42, whose head is legion/ACME-0,
// merges into ACME-0's own join branch legion/ACME-0.join: ACME-1's wait stands on legion/ACME-0
// as it was, after #43's merge (carryWait leaves a wait a join made of its branch reaches), and a
// later pull request #45 of legion/ACME-0 merges into main, which opens ACME-1's check on #45.
// The control is #42's merge into main, which opens the check on #42.
//
// The fault it catches is a join merge read as stranded although the join was made of the pull
// request's own head, under which the child's wait is spent at #42's merge and #45's merge into
// main opens no check.
func TestAChildsCheckWaitsThroughItsParentsMergeIntoItsOwnJoinBranch(t *testing.T) {
	t.Parallel()
	const root, child, repo, base = "ACME-0", "ACME-1", "acme/widgets", "legion/ACME-0"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		rootTo  string
		relands bool
	}{
		{"own_join_then_main", base + claim.JoinBranchSuffix, true},
		{"control_main", "main", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply := stackedJoinTree(t)
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 42, Branch: base, Base: tc.rootTo, HeadSHA: "head", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: base, HeadSHA: "head", State: record.PullRequestOpen})
			mergeChildAndClose(t, pool, apply, base, childAt)
			apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head", MergeSHA: "merge-42", Base: tc.rootTo, MergedAt: childAt.Add(time.Minute)})
			want := 42
			if tc.relands {
				assertWaitOf(t, pool, child, base, childAt)
				seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 45, Branch: base, Base: "main", HeadSHA: "head-45", State: record.PullRequestOpen})
				apply("root-relanded", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: childAt.Add(2 * time.Minute)})
				want = 45
			}
			if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.Number != want {
				t.Errorf("production check of %s after %s's branch %s reached main through #%d = %+v, want open on #%d", child, root, base, want, check, want)
			}
		})
	}
}

// The merge of the task that merges into the issue's default branch carries a production check
// that waits for the branch of another task of the issue where GitHub shows that merge holding the
// change (openStackedChecks, readStackedCarry, stackedCarryRead; LEGION 2026-12-21 00:27Z). ACME-0
// runs a plan of four tasks: z, the task that merges, on legion/ACME-0, needs b, and b, on
// legion/ACME-0.b, needs a and c, so its pull request #44 is based on its join branch
// legion/ACME-0.b.join (record.StoredPlan.BaseOf). ACME-1, a child of ACME-0, merges #43 into
// legion/ACME-0.b and closes, so its check waits for that branch. #44 merges into
// legion/ACME-0.b.join, which leaves the wait on legion/ACME-0.b as it was, after #43's merge,
// since the join was made of #44's own head (carryWait). z then joins b, after #43's merge, so z's
// branch holds merge-43, and z's own #45, at head-45, merges legion/ACME-0 into main at merge-45.
// #45's merge asks GitHub whether head-45 holds merge-43, the waiting change's own merge
// (waitingMergeCommit), and the answer ahead opens ACME-1's check on #45, whether #44 merged
// before #45 or a minute after it with its event first (own_head_join_applied_before_the_merge):
// the join leaves the wait's time at #43's merge, before #45's. The control: a wait on another
// issue's branch (legion/ACME-7) is not carried: no read is asked for, no check opens and the
// wait stands.
//
// The fault it catches is a merge of the task that merges that carries a needed task's wait
// unread, or none.
func TestTheMergeOfTheTaskThatMergesCarriesAWaitOnANeededTasksBranch(t *testing.T) {
	t.Parallel()
	const root, child, repo, task = "ACME-0", "ACME-1", "acme/widgets", "legion/ACME-0.b"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		// base is where #43 merges; joinedAt is when #44 merges into its join branch, after
		// childAt; opens says #45's merge, two minutes after childAt, opens the check.
		base     string
		joinedAt time.Duration
		opens    bool
	}{
		{"needed_tasks_branch", task, time.Minute, true},
		{"control_another_issues_branch", "legion/ACME-7", time.Minute, false},
		{"own_head_join_applied_before_the_merge", task, 3 * time.Minute, true},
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
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: tc.base, HeadSHA: "head", State: record.PullRequestOpen})
			mergeChildAndClose(t, pool, apply, tc.base, childAt)
			joined := intake.PullRequestMerged{Repo: repo, Number: 44, HeadSHA: "head-44", MergeSHA: "merge-44", Base: task + claim.JoinBranchSuffix,
				MergedAt: childAt.Add(tc.joinedAt)}
			apply("task-merged", joined)
			assertWaitOf(t, pool, child, tc.base, childAt)
			apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-45", MergeSHA: "merge-45", Base: "main", MergedAt: childAt.Add(2 * time.Minute)})
			reads := answerCarryReads(t, pool, apply, child, map[string][]string{"head-45": {"merge-43"}}, "")
			check := productionCheck(t, pool, child)
			if !tc.opens {
				if len(reads) != 0 || check != nil {
					t.Errorf("after #45 merged into main, %s's reads = %+v and production check = %+v, want neither: its wait on %s after %s is not carried by that merge",
						child, reads, check, tc.base, childAt)
				}
				assertWaitOf(t, pool, child, tc.base, childAt)
				return
			}
			if want := []carryRead{{issue: child, base: task, commit: "merge-43", head: "head-45"}}; !slices.Equal(reads, want) {
				t.Errorf("the stacked carry reads after #45 merged into main = %+v, want %+v: the compare of #43's merge on %s with #45's", reads, want, task)
			}
			if check == nil || !check.Open() || check.Number != 45 || check.MergeSHA != "merge-45" {
				t.Errorf("production check of %s after z's #45 merged into main = %+v, want open on #45's merge-45: GitHub shows #45's head-45 holding merge-43", child, check)
			}
		})
	}
}

// stackedJoinTree seeds ACME-0, a root, and its child ACME-1 in merging, with their architects, on
// an engine that checks production, and answers the pool and the apply of a fact. With no tasks
// ACME-0 stands implementing on no plan rows (seedAt); with tasks it stands where their plan puts
// it (seedTasks).
func stackedJoinTree(t *testing.T, tasks ...planTask) (*pgxpool.Pool, func(string, intake.Fact)) {
	t.Helper()
	const root, child, repo = "ACME-0", "ACME-1", "acme/widgets"
	pool := migratedPool(t)
	cfg := Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(),
		ProductionCheckRole: claim.RoleTester, ProductionCheckBound: checkBound}
	engine := New(record.NewStore(), cfg, nil, testCore)
	apply := func(id string, fact intake.Fact) {
		t.Helper()
		if result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "stacked-join", id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
		}
	}
	rootIssue := record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}
	if len(tasks) == 0 {
		seedAt(t, pool, rootIssue, phase.Implementing)
	} else {
		rootIssue.Phase, rootIssue.LastDispatchSeq = phase.Merging, 1
		seedIssue(t, pool, rootIssue)
		seedTreeLifecycle(t, pool, root)
		seedTasks(t, pool, root, rootIssue.Generation, tasks...)
	}
	seedAt(t, pool, record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}, phase.Merging)
	seedStackedArchitects(t, pool, root, child)
	return pool, apply
}

// mergeChildAndClose merges ACME-1's own #43 into base at childAt, at merge-43, and closes ACME-1,
// whose production check then waits for base.
func mergeChildAndClose(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact), base string, childAt time.Time) {
	t.Helper()
	mergeChildAtAndClose(t, pool, apply, base, "merge-43", childAt)
}

// mergeChildAtAndClose is mergeChildAndClose with the merge commit GitHub's event names, "" for
// none.
func mergeChildAtAndClose(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact), base, mergeSHA string, childAt time.Time) {
	t.Helper()
	const root, child, repo = "ACME-0", "ACME-1", "acme/widgets"
	apply("child-merged", intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: mergeSHA, Base: base, MergedAt: childAt})
	apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
		Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B", ActorSession: "session-" + root})
	closed := storedIssue(t, pool, child)
	// The admission stub does not record the Dispatch observation.
	closed.Status, closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, record.DoneStatus, 2
	seedIssue(t, pool, closed)
	assertWaitOf(t, pool, child, base, childAt)
}
