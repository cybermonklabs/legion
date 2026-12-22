package record

import (
	"fmt"
	"slices"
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

func TestTheLegacyBareBranchFallbackDoesNotDependOnPlanWork(t *testing.T) {
	t.Parallel()
	bare := claim.IssueBranch(planIssue)
	for _, tt := range []struct {
		name     string
		state    TaskState
		stepType plan.Type
		branch   string
		want     string
	}{
		{name: "started without work", state: TaskRunning, stepType: plan.TypeReview, want: "a"},
		{name: "started with work", state: TaskRunning, stepType: plan.TypeImplementation, want: "a"},
		{name: "waiting", state: TaskWaiting, stepType: plan.TypeReview},
		{name: "explicit assignment", state: TaskWaiting, stepType: plan.TypeReview, branch: bare, want: "a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := StoredPlan{Tasks: []PlanTask{{Task: "a", Branch: tt.branch, State: tt.state}}, Steps: map[string][]PlanStep{
				"a": {{Type: tt.stepType}},
			}}
			if task, ok := p.AssignedTaskOfBranch(planIssue, bare); task != tt.want || ok != (tt.want != "") {
				t.Fatalf("bare branch owner = %q, %t; want %q", task, ok, tt.want)
			}
		})
	}
}

func TestMergeHistoryKeepsTheLegacyBareBranchFallback(t *testing.T) {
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
				if got := history.Evidence.PullRequest; got == nil || got.Number != 20 {
					t.Fatalf("history for a branchless %s task uses pull request %+v, want #20 from the bare branch", kind, got)
				}
			})
		})
	}
}

func TestTreeClearKeepsTheEndedPullRequestsOfBothTasksAtTheirMerges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		root := issueFixture(planIssue)
		root.Parent = nil
		child := issueFixture("LEGION-209")
		child.Tree, child.Parent, child.Generation = root.Key, &root.Key, root.Generation-1
		seedAt(t, tx, root, phase.Admitted)
		seedAt(t, tx, child, phase.Admitted)

		tasks := []PlanTask{
			{Task: "build", State: TaskDone, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
			{Task: "ship-a", State: TaskRunning, Needs: []string{"build"}, Merges: true, Place: TaskPlace{Kind: PlaceMerge}},
			{Task: "ship-b", State: TaskRunning, Needs: []string{"build"}, Merges: true, Place: TaskPlace{Kind: PlaceMerge}},
			{Task: "ship-c", State: TaskRunning, Needs: []string{"build"}, Merges: true, Place: TaskPlace{Kind: PlaceRetro}},
		}
		steps := make([]PlanStep, len(tasks))
		for i := range tasks {
			tasks[i].Issue, tasks[i].Generation, tasks[i].PlanVersion = child.Key, child.Generation, 1
			steps[i] = PlanStep{Issue: child.Key, Generation: child.Generation, Task: tasks[i].Task,
				Position: 1, Role: "tester", Type: plan.TypeTesting}
		}
		steps[0].Role, steps[0].Type = "implementer", plan.TypeImplementation
		putPlan(t, tx, PlanVersion{Issue: child.Key, Generation: child.Generation, Version: 1, ArtifactID: planAuthor,
			Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}, tasks, steps)
		for i, task := range tasks[1:] {
			branch, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, child.Key, child.Generation, task.Task).ID)
			must(t, err)
			must(t, records.PutPullRequest(ctx, tx, PullRequest{
				Issue: child.Key, Task: task.Task, Repo: child.Repo, Number: 41 + i, Branch: branch, Base: child.DefaultBranch,
				State: PullRequestMerged, HeadSHA: "head-" + task.Task, MergeSHA: "merged-" + task.Task,
				HeadUpdatedAt: planGivenAt, MergedAt: planGivenAt, Failing: []string{},
			}))
		}
		_, err := records.ClearTreeGeneration(ctx, tx, root.Key, root.Generation-1, forgetNothing)
		must(t, err)
		got := rowsText(t, tx, `select number::text from pull_requests where issue = $1 order by number`, child.Key)
		if !slices.Equal(got, []string{"41", "42"}) {
			t.Fatalf("pull requests after the tree clear = %v, want 41 and 42 at their merges, not 43 at its retro", got)
		}
	})
}

func TestPlanWorkKeepsLegacyAndCarriedNeedReadiness(t *testing.T) {
	t.Parallel()
	p := StoredPlan{Tasks: []PlanTask{
		{Task: "carried", Merges: true, State: TaskPassed, EndedUnmerged: true},
		{Task: "consumer", Needs: []string{"carried"}},
		{Task: "unknown", Needs: []string{"missing"}},
	}, Steps: map[string][]PlanStep{
		"unknown": {{Type: plan.TypeTesting}},
	}}
	legacy := p.TaskWork()
	if legacy.NeedsDone(&p.Tasks[1]) {
		t.Fatal("legacy run starts on a passed but unfinished task")
	}

	p.TaskAttestations = true
	current := p.TaskWork()
	if !current.NeedsDone(&p.Tasks[1]) {
		t.Fatal("attesting run waits for the merge of a carried unmerged task")
	}
	if current.NeedsDone(&p.Tasks[2]) {
		t.Fatal("attesting run starts on an unknown need")
	}
	if current.NoWork("unknown") || current.NoWork("missing") {
		t.Fatal("unknown need or missing task is classified as workless")
	}
}
