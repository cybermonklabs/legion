package record

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func TestAJoinIgnoresTheReportedHeadOfANoWorkNeed(t *testing.T) {
	t.Parallel()
	a := PlanTask{Task: "a", PassedHead: "h1", State: TaskRunning}
	b := PlanTask{Task: "b", Needs: []string{"a"}}
	p := &StoredPlan{Tasks: []PlanTask{a, b}, Steps: map[string][]PlanStep{
		"a": {{Role: "tester", Type: "testing"}},
		"b": {{Role: "implementer", Type: "implementation"}},
	}}
	if heads, ready := p.JoinInputs(b.Task); ready || len(heads) != 0 {
		t.Fatalf("join before a passes = %+v, ready %t; want waiting", heads, ready)
	}
	p.Tasks[0].State = TaskDone
	if heads, ready := p.JoinInputs(b.Task); !ready || len(heads) != 0 {
		t.Fatalf("join after a passes = %+v, ready %t; want ready with no input", heads, ready)
	}
}

func TestJoinPlanningDoesNotAllocateAWorkGraphPerNeed(t *testing.T) {
	const pairs = 40
	p := StoredPlan{Steps: make(map[string][]PlanStep)}
	task := PlanTask{Task: "consumer"}
	add := func(id string, kind plan.Type, needs ...string) {
		p.Tasks = append(p.Tasks, PlanTask{Task: id, Needs: needs, State: TaskDone, PassedHead: id + "-head"})
		p.Steps[id] = []PlanStep{{Type: kind}}
	}
	add("impl", plan.TypeImplementation)
	add("report", plan.TypeTesting)
	for i := range pairs {
		work, noWork := fmt.Sprintf("work-%d", i), fmt.Sprintf("report-%d", i)
		add(work, plan.TypeTesting, "impl")
		add(noWork, plan.TypeTesting, "report")
		task.Needs = append(task.Needs, work, noWork)
	}
	add("merged", plan.TypeImplementation)
	p.Tasks[len(p.Tasks)-1].Merges = true
	add("carried", plan.TypeImplementation)
	p.Tasks[len(p.Tasks)-1].EndedUnmerged = true
	task.Needs = append(task.Needs, "merged", "carried")
	p.Tasks = append(p.Tasks, task)

	assertBudget := func(t *testing.T, plan func()) {
		t.Helper()
		// The result and the snapshot can allocate a few maps or slices. They must not
		// allocate a separate full-plan index for each of the 80 nonleaf needs.
		if got := testing.AllocsPerRun(10, plan); got >= pairs {
			t.Errorf("join allocates %.0f objects for %d mixed nonleaf needs; want fewer than %d", got, 2*pairs, pairs)
		}
	}
	t.Run("branch_plan", func(t *testing.T) {
		assertBudget(t, func() {
			join, err := p.JoinOf(Issue{Key: planIssue}, task)
			if err != nil || len(join.Needs) != pairs || join.Needs[0].Task != "work-0" ||
				len(join.Merged) != 1 || join.Merged[0].Task != "merged" || !join.FromDefault || !join.OnJoinBranch {
				t.Fatalf("join = %+v, %v; want %d branch inputs and one merge on main", join, err, pairs)
			}
		})
	})
	t.Run("heads", func(t *testing.T) {
		assertBudget(t, func() {
			heads, ready := p.JoinInputs(task.Task)
			if !ready || len(heads) != pairs+2 || heads["work-0"] != "work-0-head" ||
				heads["impl"] != "impl-head" || heads["merged"] != "merged-head" {
				t.Fatalf("heads = %v, ready %t; want %d branch inputs and both implementation heads", heads, ready, pairs)
			}
		})
	})
}

func TestOnlyAWorkingLegacyTaskClaimsTheBareBranch(t *testing.T) {
	t.Parallel()
	bare := claim.IssueBranch(planIssue)
	for _, tt := range []struct {
		name       string
		typeOfStep plan.Type
		branch     string
		want       string
	}{
		{name: "branchless no-work", typeOfStep: "review"},
		{name: "working legacy", typeOfStep: "implementation", want: "a"},
		{name: "explicit assignment", typeOfStep: "review", branch: bare, want: "a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := StoredPlan{Tasks: []PlanTask{{Task: "a", Branch: tt.branch, State: TaskRunning}}, Steps: map[string][]PlanStep{
				"a": {{Type: tt.typeOfStep}},
			}}
			if task, ok := p.AssignedTaskOfBranch(planIssue, bare); task != tt.want || ok != (tt.want != "") {
				t.Fatalf("bare branch owner = %q, %t; want %q", task, ok, tt.want)
			}
		})
	}
}

func TestMergeHistoryDoesNotBorrowTheBareBranchForNoWork(t *testing.T) {
	t.Parallel()
	for _, kind := range []plan.Type{plan.TypeReview, plan.TypeImplementation} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st, records := migratedStore(t), NewStore()
			inTx(t, st, func(tx pgx.Tx) {
				issue := issueFixture(planIssue)
				issue.Generation = 1
				seedAt(t, tx, issue, phase.Admitted)
				v := PlanVersion{Issue: planIssue, Generation: 1, Version: 1, ArtifactID: planAuthor,
					Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
				putPlan(t, tx, v, []PlanTask{{Issue: planIssue, Generation: 1, PlanVersion: 1, Task: "a",
					State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}}},
					[]PlanStep{{Issue: planIssue, Generation: 1, Task: "a", Position: 1, Role: string(kind), Type: kind}})
				must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: planIssue, Repo: issue.Repo,
					Number: 20, Branch: claim.IssueBranch(planIssue), Base: issue.DefaultBranch,
					HeadSHA: strings.Repeat("a", 40), MergeSHA: strings.Repeat("b", 40), State: PullRequestMerged}))
				history, err := records.MergeHistoryOf(ctx, tx, planIssue)
				must(t, err)
				if got := history.Evidence.PullRequest; (got != nil) != (kind == plan.TypeImplementation) {
					t.Fatalf("history for a branchless %s task uses pull request %+v", kind, got)
				}
			})
		})
	}
}
