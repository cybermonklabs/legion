package workflow

import (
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

type mergeCase struct {
	base      string
	otherPull bool
	child     bool
}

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

type movedOn struct {
	phase                phase.Phase
	status               string
	retros               int
	reportDefect, toRoot bool
}

func TestAMergeIntoAnotherIssuesBranchIsTakenAtTheMoveIntoMerging(t *testing.T) {
	t.Parallel()
	const key, other = "LEGION-208", "LEGION-300"
	reviewing := func(t *testing.T) (*pgxpool.Pool, *Engine) {
		t.Helper()
		pool := migratedPool(t)
		engine, _ := loggedEngine()
		stepRoot(t, pool, phase.Admitted)
		seedAt(t, pool, record.Issue{Key: other, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: other,
			Project: "LEGION", Title: other, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "W", LastDispatchSeq: 1}, phase.Implementing)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: other, Repo: "sjawhar/legion", Number: 50,
			Branch: claim.IssueBranch(other), HeadSHA: "head-50", Failing: []string{}})
		seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
		move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		if w := walkOf(t, pool, engine, key); !w.RetroBesideMerge {
			t.Fatalf("the walk of %s = %v, want the retro beside the merge", key, w.Line)
		}
		return pool, engine
	}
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
		"the pass of the last step": func(t *testing.T, base string) movedOn {
			pool, engine := reviewing(t)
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
