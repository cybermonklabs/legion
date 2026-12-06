package record

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Which tasks of a stored plan merge is the one rule of the plan (plan.Merging), read over each
// task that is not left, as its row gives it. A left task, whose issue left the workflow before it
// was done, neither merges nor needs: a need that only it names keeps no task from merging. So in
// the plan of a (done), b (left, needing a) and c (waiting), a and c merge; with b waiting, b and
// c merge, and a, which b needs, does not.
//
// The fault it catches is a left task's need keeping the task it needs from merging (its control:
// the rule read over every row, under which the first plan gives [b c]).
func TestTheMergeRuleReadsEachTaskThatIsNotLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		b    TaskState
		want []string
	}{
		{"b left", TaskLeft, []string{"a", "c"}},
		{"b waiting", TaskWaiting, []string{"b", "c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := StoredPlan{Tasks: []PlanTask{
				{Task: "a", State: TaskDone},
				{Task: "b", State: tc.b, Needs: []string{"a"}},
				{Task: "c", State: TaskWaiting},
			}}
			if got := stored.Merging(); !slices.Equal(got, tc.want) {
				t.Fatalf("Merging = %q, want %q", got, tc.want)
			}
		})
	}
}

// The stored rule reads each row's merges and part as the plan's rule does. It selects b even
// though c needs it, and selects c and f because no task needs them. It omits f1, a part that
// does not say merges. The left tasks m and n take no part in the rule.
//
// The faults it catches are losing merges or the task's part when reading a row. Without merges
// the rule omits b. Without PartOf the rule includes f1 as a top-level task.
func TestTheStoredRuleReadsEachRowsMergesAndTheTaskItIsAPartOf(t *testing.T) {
	t.Parallel()
	stored := StoredPlan{Tasks: []PlanTask{
		{Task: "b", State: TaskWaiting, Merges: true},
		{Task: "c", State: TaskWaiting, Needs: []string{"b"}},
		{Task: "f", State: TaskRunning},
		{Task: "f1", State: TaskWaiting, PartOf: "f"},
		{Task: "m", State: TaskLeft, Merges: true},
		{Task: "n", State: TaskLeft, Needs: []string{"m"}},
	}}
	if got, want := stored.Merging(), []string{"b", "c", "f"}; !slices.Equal(got, want) {
		t.Fatalf("Merging = %q, want %q", got, want)
	}
}

// Whether a task's work merged is its pull request's fact (WorkMerged), never its place. So in a
// plan of b, done, and f, which needs b, b is out of the rule in force (Merging is f alone), and
// the tasks that have a merge, done or to come (TasksThatMerge), hold b only where its pull request
// is recorded merged: not where it is open, nor where b has none, though b is done at its merge.
//
// The fault it catches is a merge read from the task's place, under which a person's done at the
// merge reads as a merge (its control: WorkMerged reading done at the merge, under which the open
// and the missing rows fail).
func TestAMergedTaskStaysMergedWhenAVersionNeedsIt(t *testing.T) {
	merge := TaskPlace{Kind: PlaceMerge}
	step := TaskPlace{Kind: PlaceStep, Position: 1}
	for _, tc := range []struct {
		name  string
		place TaskPlace
		pr    PullRequestState
		want  []string
	}{
		{"merged PR, done at merge", merge, PullRequestMerged, []string{"b", "f"}},
		{"open PR, done at merge", merge, PullRequestOpen, []string{"f"}},
		{"no PR, done at merge", merge, "", []string{"f"}},
		{"merged PR, done at step", step, PullRequestMerged, []string{"b", "f"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored, prs := planAndPullRequests(t, []PlanTask{
				{Task: "b", State: TaskDone, Place: tc.place},
				{Task: "f", State: TaskWaiting, Needs: []string{"b"}},
			}, map[string]PullRequestState{"b": tc.pr})
			if got, want := WorkMerged(TaskID{id: "b"}, prs), tc.pr == PullRequestMerged; got != want {
				t.Errorf("WorkMerged(b) = %t, want %t", got, want)
			}
			if got := stored.Merging(); !slices.Equal(got, []string{"f"}) {
				t.Errorf("Merging = %q, want f alone: f needs b", got)
			}
			if got := stored.TasksThatMerge(prs); !slices.Equal(got, tc.want) {
				t.Errorf("TasksThatMerge = %q, want %q", got, tc.want)
			}
		})
	}
}

// A pull request can merge after its issue leaves, so TasksThatMerge reads each left task as it
// stood before its leave, with its needs, plus each task whose pull request is recorded merged;
// Merging, the rule in force, reads no left row. So of a and b, which needs a, both left, b has a
// merge, and a has one too once its pull request merged.
//
// The fault it catches is a left row dropped from the tasks that have a merge (its control:
// TasksThatMerge reading as Merging, without the left rows, under which every row fails).
func TestTasksThatMergeReadsALeftRowAsItStoodBeforeItsLeave(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows []PlanTask
		prs  map[string]PullRequestState
		want []string
	}{
		{"one task parked at its review", []PlanTask{
			{Task: "c", State: TaskLeft, Place: TaskPlace{Kind: PlaceStep, Position: 3}},
		}, nil, []string{"c"}},
		{"b needs a, both left", []PlanTask{
			{Task: "a", State: TaskLeft, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
			{Task: "b", State: TaskLeft, Needs: []string{"a"}, Place: TaskPlace{Kind: PlaceRetro}},
		}, nil, []string{"b"}},
		{"one task left at its merge", []PlanTask{
			{Task: "m", State: TaskLeft, Place: TaskPlace{Kind: PlaceMerge}},
		}, map[string]PullRequestState{"m": PullRequestOpen}, []string{"m"}},
		{"a merged before leaving, b still needs a", []PlanTask{
			{Task: "a", State: TaskLeft, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
			{Task: "b", State: TaskLeft, Needs: []string{"a"}, Place: TaskPlace{Kind: PlaceRetro}},
		}, map[string]PullRequestState{"a": PullRequestMerged}, []string{"a", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored, prs := planAndPullRequests(t, tc.rows, tc.prs)
			if got := stored.TasksThatMerge(prs); !slices.Equal(got, tc.want) {
				t.Fatalf("TasksThatMerge = %q, want %q", got, tc.want)
			}
			if got := stored.Merging(); len(got) != 0 {
				t.Fatalf("Merging = %q, want none: it reads no left row", got)
			}
		})
	}
}

func planAndPullRequests(t *testing.T, rows []PlanTask, states map[string]PullRequestState) (*StoredPlan, []PullRequest) {
	t.Helper()
	st := migratedStore(t)
	records := NewStore()
	ctx := t.Context()
	issue := issueFixture(planIssue)
	var stored *StoredPlan
	var prs []PullRequest
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
			Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		for i := range rows {
			rows[i].Issue, rows[i].Generation, rows[i].PlanVersion = v.Issue, v.Generation, v.Version
		}
		putPlan(t, tx, v, rows, nil)
		for i, row := range rows {
			state := states[row.Task]
			if state == "" {
				continue
			}
			branch, err := records.AssignTaskBranch(ctx, tx, issue.Key, issue.Generation, row.Task)
			must(t, err)
			pr := taskPullRequest(issue.Key, row.Task, branch, 41+i)
			pr.State = state
			if state == PullRequestMerged {
				pr.MergeSHA = "merge-" + row.Task
			}
			must(t, records.PutPullRequest(ctx, tx, pr))
		}
		var err error
		stored, err = records.Plan(ctx, tx, issue.Key, issue.Generation)
		must(t, err)
		prs, err = records.TaskPullRequestRows(ctx, tx, issue.Key)
		must(t, err)
	})
	return stored, prs
}
