package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// closesOf42 is the one row that closes the open pull requests of b and c, #45 and #46, which the
// merge of a's own #42 queues (closeOtherTaskPullRequests).
var closesOf42 = []record.TaskPullRequestsClose{{Generation: 1, Numbers: []int{45, 46}, Comment: "Merged in #42."}}

// mergeCase is the merge of a's own #42 that mergedInto makes: the base it merges into, whether
// LEGION-300 holds its open pull request #50 on that base (otherPull), and whether LEGION-208 is a
// child of LEGION-300 (child).
type mergeCase struct {
	base      string
	otherPull bool
	child     bool
}

// mergedInto is mergesAfterTwo with LEGION-300 recorded as c says, after the merge of a's own #42
// into c.base.
func mergedInto(t *testing.T, c mergeCase) (*pgxpool.Pool, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool, apply := mergesAfterTwo(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-300", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-300", Project: "LEGION", Title: "other", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		Rank: "V", LastDispatchSeq: 1})
	if c.otherPull {
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-300", Repo: "sjawhar/legion", Number: 50,
			Branch: c.base, Base: "main", HeadSHA: "head-50", Failing: []string{}})
	}
	if c.child {
		parent := "LEGION-300"
		child := storedIssue(t, pool, "LEGION-208")
		child.Parent, child.Tree = &parent, parent
		seedIssue(t, pool, child)
		seedTreeLifecycle(t, pool, parent)
		if got := storedIssue(t, pool, "LEGION-208"); got.Parent == nil || *got.Parent != parent || got.Tree != parent {
			t.Fatalf("premise: LEGION-208 is %+v, want a child of %s in its tree", got, parent)
		}
	}
	merge := ownMergedFact()
	merge.Base = c.base
	mustTake(t, "the merge of #42 into "+c.base, apply("merged-42", merge))
	return pool, apply
}

// The merge of the own pull request of the task that merges is the task's merge, whatever base it
// merged into: the merge is judged by the pull request alone, its number, its state and its head
// (merged). So the merge of a's own #42 into another issue's branch, with an open pull request on
// it or with none, a child's into its parent's branch, the branch of an issue the record does not
// hold, a join branch of another issue or of the issue itself, and a branch of no Legion name each
// does what the control, the same merge into main of a root or of a child, does: #42 is recorded
// as the task's own merge (record.PullRequest.MergedAsOwn), the issue's merge snapshot names #42 at
// its merge commit, the issue leaves merging for where the control's merge takes it, the close of
// b's #45 and c's #46 is queued ("Merged in #42."), no pr-merged-into-base notice is sent, and
// Legion's close of #45 that follows is the close that merge queued, which tells nobody
// (closingMerge, closedAfterMerge).
//
// The fault it catches is a merge judged by the branch it went into: a merge into another issue's
// branch or a join branch that writes no snapshot, moves no phase, closes none of the other tasks'
// pull requests and tells the architect in a notice of its own.
func TestTheOwnMergeOfTheTaskThatMergesIsItsMergeWhateverItsBase(t *testing.T) {
	t.Parallel()
	controls := map[bool]record.Issue{}
	for _, child := range []bool{false, true} {
		control, _ := mergedInto(t, mergeCase{base: "main", child: child})
		issue := storedIssue(t, control, "LEGION-208")
		if issue.Phase == phase.Merging || issue.Merge.Number != 42 || issue.Merge.SHA != "merge-42" {
			t.Fatalf("UNKNOWN: the control's merge of #42 into main (a child: %t) left LEGION-208 at %s with the snapshot %+v, want it out of merging on #42 at merge-42",
				child, issue.Phase, issue.Merge)
		}
		controls[child] = issue
	}
	for _, tc := range []struct {
		name  string
		merge mergeCase
	}{
		{"into another issue's branch", mergeCase{base: claim.IssueBranch("LEGION-300"), otherPull: true}},
		{"into another issue's branch, which holds no pull request yet", mergeCase{base: claim.IssueBranch("LEGION-300")}},
		{"a child's into its parent's branch", mergeCase{base: claim.IssueBranch("LEGION-300"), child: true}},
		{"into the branch of an issue the record does not hold", mergeCase{base: claim.IssueBranch("LEGION-999")}},
		{"into another issue's join branch", mergeCase{base: claim.IssueBranch("LEGION-300") + claim.JoinBranchSuffix}},
		{"into the join branch of another issue's task", mergeCase{base: claim.TaskBranch("LEGION-300", "b") + claim.JoinBranchSuffix}},
		{"into the issue's own join branch", mergeCase{base: claim.IssueBranch("LEGION-208") + claim.JoinBranchSuffix}},
		{"into a branch of no Legion name", mergeCase{base: "release/2026-12"}},
		{"control: into the issue's own base", mergeCase{base: "main"}},
		{"control: a child's into its own base", mergeCase{base: "main", child: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply := mergedInto(t, tc.merge)
			if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || pr.State != record.PullRequestMerged ||
				pr.Base != tc.merge.base || !pr.MergedAsOwn {
				t.Errorf("after its merge into %s #42 is %+v, want it merged there as its task's own merge", tc.merge.base, pr)
			}
			issue := storedIssue(t, pool, "LEGION-208")
			if issue.Merge.Number != 42 || issue.Merge.SHA != "merge-42" || issue.Merge.Base != tc.merge.base {
				t.Errorf("after #42 merged into %s the snapshot of LEGION-208 is %+v, want #42 at merge-42 into %s", tc.merge.base, issue.Merge, tc.merge.base)
			}
			if want := controls[tc.merge.child].Phase; issue.Phase != want {
				t.Errorf("after #42 merged into %s LEGION-208 stands at %s, want %s, where the same merge into main takes it", tc.merge.base, issue.Phase, want)
			}
			if closes := pullRequestCloses(t, pool); !reflect.DeepEqual(closes, closesOf42) {
				t.Errorf("the rows that close pull requests after the merge of #42 into %s = %+v, want %+v", tc.merge.base, closes, closesOf42)
			}
			if told := noticesOf(t, pool, "LEGION-208", record.NoticeKind("pr-merged-into-base")); len(told) != 0 {
				t.Errorf("after #42 merged into %s LEGION-208's architect holds pr-merged-into-base %+v, want none", tc.merge.base, told)
			}
			mustTake(t, "Legion's close of #45", apply("closed-45", closeOf(45, 2)))
			toldNoClose(t, pool, "LEGION-208", "Legion's close of #45 after #42 merged into "+tc.merge.base)
		})
	}
}

// childInMergingOn stands ACME-1, a child of ACME-0, in merging after its retro, with its own pull
// request #43 open against base; ACME-0 holds no pull request. It answers the pool and the engine
// the merge of #43 is then applied on.
func childInMergingOn(t *testing.T, base string) (*pgxpool.Pool, *Engine) {
	t.Helper()
	const root, child, repo = "ACME-0", "ACME-1", "acme/widgets"
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps()}, nil, testCore)
	seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "child", Phase: phase.Retro, Status: "retro", Generation: 1, Rank: "B"}, phase.Retro)
	seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: base,
		HeadSHA: "head", State: record.PullRequestOpen})
	project, err := claim.ProjectToken("ACME")
	if err != nil {
		t.Fatal(err)
	}
	implementer, err := claim.NewToken(project, child, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	seedPhase(t, pool, record.PhaseRow{Issue: child, Role: claim.RoleImplementer, Claim: implementer})

	retro := intake.HandoffComplete{Issue: child, Generation: 1, Role: claim.RoleImplementer,
		Claim: implementer, Summary: "retro done", Commit: "head"}
	if result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", "retro", retro, completion(pool, engine, "retro"), engine, admissionStub{}); err != nil || result.Refusal != nil {
		t.Fatalf("ApplyFact retro = %+v, %v", result.Refusal, err)
	}
	if got := storedIssue(t, pool, child).Phase; got != phase.Merging {
		t.Fatalf("%s phase before the merge = %s, want %s", child, got, phase.Merging)
	}
	return pool, engine
}

// A child's merge of its own pull request is its merge, whatever base it merged into: the issue's
// own base main, a long-lived base of the project, a per-issue base, a branch of the issue's own,
// a task's branch of its own, the branch of its parent, which has opened no pull request yet, a
// task's branch of the parent, the branch of an issue the record does not hold, and a join branch
// of the parent, of a task of the parent, of the child itself or of a task of its own. Each records
// #43 as the task's own merge (record.PullRequest.MergedAsOwn), moves the child from merging to
// verifying, where its close waits for the checks of its goal, writes its merge snapshot on #43 at
// merge-43 into that base, and tells nobody pr-merged-into-base. main is the control.
//
// The fault it catches is a merge judged by the name of the branch it went into, under which a
// merge into a branch that names another issue, or into a join branch, left the child in merging
// with no snapshot.
func TestAChildsMergeIntoAnyBaseIsItsMerge(t *testing.T) {
	t.Parallel()
	const root, child, repo = "ACME-0", "ACME-1", "acme/widgets"
	for _, tc := range []struct {
		name string
		base string
	}{
		{"own_base", "main"},
		{"long_lived_base", "release/2026-12"},
		{"per_issue_base", "acme-7/base"},
		{"own_branch", "acme-1/task-base"},
		{"own_task_legion_branch", "legion/ACME-1.b"},
		{"parent_branch_with_no_pull_request", "legion/ACME-0"},
		{"task_branch_of_the_parent", "legion/ACME-0.b"},
		{"unrecorded_legion_branch", "legion/ACME-9"},
		{"join_branch_of_the_parent", "legion/ACME-0.join"},
		{"join_branch_of_a_task_of_the_parent", "legion/ACME-0.b.join"},
		{"own_join_branch", "legion/ACME-1.join"},
		{"join_branch_of_an_own_task", "legion/ACME-1.b.join"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := childInMergingOn(t, tc.base)
			if tc.name == "own_branch" {
				// Under the (repo, number) key, an issue's plan names the branch its own pull
				// request sits on, so another unlinked row of the same issue on a different branch
				// is not the issue's own pull request.
				givenBy, err := claim.NewToken("acme", root, claim.RoleArchitect)
				if err != nil {
					t.Fatal(err)
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					v := record.PlanVersion{Issue: child, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
						Source: record.PlanSourceOwner, GivenBy: givenBy, GivenAt: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
					task := record.PlanTask{Issue: child, Generation: 1, Task: "default", PlanVersion: 1, Branch: "legion/ACME-1",
						BlockText: "Build it.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}}
					step := record.PlanStep{Issue: child, Generation: 1, Task: "default", Position: 1, Role: "implementer", Type: "implementing"}
					return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, []record.PlanStep{step})
				})
				seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 44, Branch: tc.base,
					Base: "main", HeadSHA: "base-head", State: record.PullRequestOpen})
			}
			merge := intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: tc.base,
				MergedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}
			if result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", "merged", merge, engine, admissionStub{}); err != nil || result.Refusal != nil {
				t.Fatalf("ApplyFact merged = %+v, %v", result.Refusal, err)
			}
			if pr := storedPullRequest(t, pool, repo, 43); pr == nil || pr.State != record.PullRequestMerged || pr.Base != tc.base || !pr.MergedAsOwn {
				t.Errorf("#43 after its merge into %s = %+v, want it merged there as the task's own merge", tc.base, pr)
			}
			if got := storedIssue(t, pool, child).Phase; got != phase.Verifying {
				t.Errorf("%s phase after the merge into %s = %s, want %s", child, tc.base, got, phase.Verifying)
			}
			if got := storedIssue(t, pool, child).Merge; got.Number != merge.Number || got.SHA != merge.MergeSHA || got.Base != tc.base {
				t.Errorf("%s merge snapshot after the merge into %s = %+v, want #%d at %s into %s", child, tc.base, got, merge.Number, merge.MergeSHA, tc.base)
			}
			if got := noticesOf(t, pool, child, record.NoticeKind("pr-merged-into-base")); len(got) != 0 {
				t.Errorf("%s holds pr-merged-into-base %+v after the merge into %s, want none", child, got, tc.base)
			}
		})
	}
}

// movedOn is where an issue stands after the move that took a merge made before merging: its phase
// and status, how many times its retro beside the merge started, and whether that retro's tasks
// send findings to report_defect (openMergedFindingsClause) or to the root architect
// (findingsClause).
type movedOn struct {
	phase                phase.Phase
	status               string
	retros               int
	reportDefect, toRoot bool
}

// A merge of the task's own pull request into another Legion issue's branch before the move into
// merging is taken at that move exactly as the same merge into main is, whichever move it is
// (startMove, mergeClosesAtMove): the release of a parent held for its child before its merge and
// its retro, once the child leaves (StartHeldRetro), and the pass of the last step of a parent with
// nothing beneath it (transition). Each path runs once with #42 merged into main, the control, and
// once with #42 merged into LEGION-300's branch, and the two end where the control does: out of
// merging, with the same status, the same starts of the retro beside the merge and the same place
// for its findings.
//
// The fault it catches is a move into merging that judges a merge by its base, under which the
// merge into another issue's branch left the issue in merging with its findings sent elsewhere.
func TestAMergeIntoAnotherIssuesBranchIsTakenAtTheMoveIntoMerging(t *testing.T) {
	t.Parallel()
	const key, other = "LEGION-208", "LEGION-300"
	// reviewing seeds key at admitted on `implementer reviewer`, with its pull request #42, and
	// other, an issue of a tree of its own whose open pull request #50 is on its own branch, then
	// walks key to reviewing on the line of the retro beside the merge, with heldParentChild in the
	// workflow beneath it where child is true.
	reviewing := func(t *testing.T, child bool) (*pgxpool.Pool, *Engine) {
		t.Helper()
		pool := migratedPool(t)
		engine, _ := loggedEngine()
		stepRoot(t, pool, phase.Admitted)
		seedAt(t, pool, record.Issue{Key: other, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: other,
			Project: "LEGION", Title: other, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "W", LastDispatchSeq: 1}, phase.Implementing)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: other, Repo: "sjawhar/legion", Number: 50,
			Branch: claim.IssueBranch(other), HeadSHA: "head-50", Failing: []string{}})
		seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
		if child {
			stepChild(t, pool, heldParentChild, phase.Implementing, nil)
		}
		move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		if w := walkOf(t, pool, engine, key); !w.RetroBesideMerge {
			t.Fatalf("the walk of %s = %v, want the retro beside the merge", key, w.Line)
		}
		return pool, engine
	}
	// mergesInto merges #42 into base and fails unless the record holds it merged there as the
	// task's own merge.
	mergesInto := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, base string) {
		t.Helper()
		merge := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head", MergeSHA: "merge-42", Base: base,
			MergedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}
		if result := applyFacts(t, pool, engine)("merged-42", merge); result.Refusal != nil {
			t.Fatalf("the merge of #42 was refused: %+v", result.Refusal)
		}
		if pr := recordedPR(t, pool, key); pr.State != record.PullRequestMerged || pr.Base != base || !pr.MergedAsOwn {
			t.Fatalf("the pull request of %s after its merge into %s = %+v, want it merged there as the task's own merge", key, base, pr)
		}
	}
	// standing reads where key stands after the move, and the retros started since mark.
	standing := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, mark int64) movedOn {
		t.Helper()
		after := issueOf(t, pool, engine, key)
		got := movedOn{phase: after.Phase, status: after.Status}
		root := architectTopic(t, key)
		for _, retro := range retroStartsOf(supervisesSince(t, pool, key, mark)) {
			got.retros++
			got.reportDefect = got.reportDefect || strings.Contains(retro.Task, openMergedFindingsClause)
			got.toRoot = got.toRoot || strings.Contains(retro.Task, findingsClause(root))
		}
		return got
	}
	paths := map[string]func(t *testing.T, base string) movedOn{
		"the release of a parent held for its child": func(t *testing.T, base string) movedOn {
			pool, engine := reviewing(t, true)
			// heldFromMerging fails unless key is held from merging for its children, after when.
			heldFromMerging := func(when string) {
				t.Helper()
				if held := issueOf(t, pool, engine, key); !record.HeldForChildren(held) || record.PlacedAt(held) != phase.Merging {
					t.Fatalf("%s after %s stands in %s with hold %+v, want held from merging for its children", key, when, held.Phase, held.Hold)
				}
			}
			approveReview(t, pool, engine)
			heldFromMerging("the review")
			mergesInto(t, pool, engine, base)
			heldFromMerging("its merge")
			mark := lastOutboxID(t, pool)
			childLeavesDone(t, pool, engine)
			return standing(t, pool, engine, mark)
		},
		"the pass of the last step": func(t *testing.T, base string) movedOn {
			pool, engine := reviewing(t, false)
			mergesInto(t, pool, engine, base)
			issueStandsIn(t, pool, key, phase.Reviewing)
			mark := lastOutboxID(t, pool)
			approveReview(t, pool, engine)
			return standing(t, pool, engine, mark)
		},
	}
	for name, path := range paths {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			control := path(t, "main")
			if control.phase == phase.Merging {
				t.Fatalf("UNKNOWN: the control, #42 merged into main, left %s in merging after %s (%+v), want the move to take the merge", key, name, control)
			}
			if got := path(t, claim.IssueBranch(other)); got != control {
				t.Errorf("after %s with #42 merged into %s, %s stands at %+v, want %+v, where the same merge into main takes it",
					name, claim.IssueBranch(other), key, got, control)
			}
		})
	}
}
