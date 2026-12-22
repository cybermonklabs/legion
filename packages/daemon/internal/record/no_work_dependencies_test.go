package record

import (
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
