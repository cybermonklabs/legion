package record

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// putOwnPullRequest records LEGION-208 at generation 1 and task a's own pull request #41 on the
// issue's branch (the branch a one-task plan's task takes, StoredPlan.TaskOfBranch) in state, as
// the carry reads it (keepOpenReruns): the pull request whose approval the task's reruns were owed
// against.
func putOwnPullRequest(t *testing.T, tx pgx.Tx, state PullRequestState) {
	t.Helper()
	ctx := context.Background()
	issue := issueFixture(planIssue)
	issue.Generation = 1
	must(t, writeIssue(ctx, tx, NewStore(), issue))
	must(t, NewStore().PutPullRequest(ctx, tx, PullRequest{Issue: planIssue, Repo: "acme/widgets", Number: 41,
		Branch: claim.IssueBranch(planIssue), Base: "release/v7.1", HeadSHA: "head-41", Failing: []string{}, State: state}))
}

// A re-admission carries a task's reruns, with why they are owed, only where its own pull request
// stands open: the reruns were owed against the approval of the pull request its merge stands on, and
// a closed or merged one, or none, holds no merge for the stale steps to wait on (CarryPlan,
// keepOpenReruns). The open case is the control: its reruns and their reason are carried. Where a
// replacement opened on the branch after the merge's pull request closed is the task's own and open,
// the reruns are carried too, beside the pull request the merge stood on (merge_pull), which the
// carry keeps in every case: the workflow core reads the two against each other and resets the task
// for the replacement (core/workflow's resetForReplacement). The fault it catches is a carry that
// copies the reruns whatever the own pull request's state, so the new generation starts a stale step
// for a pull request that will not merge.
func TestACarriedTaskKeepsItsRerunsOnlyWhileItsOwnPullRequestIsOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	const why = "the head changed without a forward merge of main"
	for _, tc := range []struct {
		name     string
		state    PullRequestState
		none     bool
		replaced bool
		want     []int64
	}{
		{name: "open", state: PullRequestOpen, want: []int64{2, 3}},
		{name: "closed unmerged", state: PullRequestClosed},
		{name: "merged", state: PullRequestMerged},
		{name: "no pull request", none: true},
		{name: "closed unmerged and replaced on its branch", state: PullRequestClosed, replaced: true, want: []int64{2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			inTx(t, st, func(tx pgx.Tx) {
				putKeyedPlan(t, tx, 1, 1,
					PlanStep{Role: "implementer", Type: "implementation", Agent: "implementer"},
					PlanStep{Role: "tester", Type: "testing", Agent: "tester"},
					PlanStep{Role: "reviewer", Type: "review", Agent: "reviewer"})
				must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceMerge}, TaskRunning))
				if tc.none {
					issue := issueFixture(planIssue)
					issue.Generation = 1
					must(t, writeIssue(ctx, tx, records, issue))
				} else {
					putOwnPullRequest(t, tx, tc.state)
				}
				if tc.replaced {
					must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: planIssue, Repo: "acme/widgets", Number: 42,
						Branch: claim.IssueBranch(planIssue), Base: "release/v7.1", HeadSHA: "head-41", Failing: []string{}, State: PullRequestOpen}))
				}
				must(t, records.SetTaskReruns(ctx, tx, planIssue, 1, "a", []int64{2, 3}, why))
				must(t, records.SetMergePull(ctx, tx, planIssue, 1, "a", 41))
				must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
				a, ok := readPlan(t, tx, planIssue, 2).TaskOf("a")
				wantWhy := ""
				if len(tc.want) > 0 {
					wantWhy = why
				}
				if !ok || !slices.Equal(a.Reruns, tc.want) || a.RerunWhy != wantWhy || a.MergePull != 41 {
					t.Fatalf("task a carried to generation 2 with its own pull request %s reads the reruns %v owed for %q on #%d (found %t), "+
						"want %v owed for %q on #41", tc.name, a.Reruns, a.RerunWhy, a.MergePull, ok, tc.want, wantWhy)
				}
				if old, _ := readPlan(t, tx, planIssue, 1).TaskOf("a"); !slices.Equal(old.Reruns, []int64{2, 3}) || old.RerunWhy != why {
					t.Fatalf("the carry changed the reruns of the generation it leaves to %v owed for %q, want [2 3] owed for %q",
						old.Reruns, old.RerunWhy, why)
				}
			})
		})
	}
}

func TestACarriedPassedTaskKeepsItsRerunsWithoutAPullRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	records := NewStore()
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		issue := issueFixture(planIssue)
		issue.Generation = 1
		must(t, writeIssue(ctx, tx, records, issue))
		review := PlanStep{Role: "reviewer", Type: "review", Agent: "reviewer"}
		test := PlanStep{Role: "tester", Type: "testing", Agent: "tester"}
		putKeyedPlan(t, tx, 1, 1, review, test)
		place := TaskPlace{Kind: PlaceStep, Position: 2}
		id := taskOf(t, tx, planIssue, 1, "a").ID
		must(t, records.MoveTask(ctx, tx, id, place, TaskPassed))
		const why = "its later step passed at a new head"
		must(t, records.SetTaskReruns(ctx, tx, planIssue, 1, "a", []int64{1}, why))
		must(t, records.MoveTask(ctx, tx, id, place, TaskPassed))
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
		task := taskOf(t, tx, planIssue, 2, "a")
		if task.State != TaskPassed || !slices.Equal(task.Reruns, []int64{1}) || task.RerunWhy != why || task.MergePull != 0 {
			t.Fatalf("carried task = %+v, want a passed task still owing step 1 for %q without a merge binding", task, why)
		}
		must(t, records.MoveTask(ctx, tx, task.ID, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
		if next := taskOf(t, tx, planIssue, 2, "a"); len(next.Reruns) != 0 || next.RerunWhy != "" {
			t.Fatalf("the move to a normal step left reruns %v owed for %q", next.Reruns, next.RerunWhy)
		}
	})
}

// Every rerun place of a stored task is a step of the task's line that is not its merge (CHECK's
// premise for S3OnMain of 2026-12-20 18:34Z, the loader's ledger row): the record keeps a task's
// stale steps that run again at its merge in plan_tasks.reruns, which the workflow core alone writes
// (SetTaskReruns), and a task's merge is no plan step, so each rerun must be the position of one of
// the task's plan_steps rows. The test reads the task back where the premise could break:
//
//   - (a) the core's write: reruns [2, 3] at the tester's and the reviewer's steps read back as written.
//   - (b) a carried re-admission (CarryPlan, carried) while task a's own pull request stands open:
//     the task of the next generation keeps them.
//   - (c) a new version of the plan that drops the reviewer's step: the task keeps [2] alone, its
//     order kept, so no rerun names a place the new line lacks.
//
// A writer that stores a place that is no step of the line, a merge or one beyond the line, makes it
// fail (its plant, s3-reruns-plant.patch, has SetTaskReruns store one more place).
func TestATasksRerunsAreStepsOfItsLine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	threeSteps := []PlanStep{
		{Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Role: "tester", Type: "testing", Agent: "tester"},
		{Role: "reviewer", Type: "review", Agent: "reviewer"},
	}
	// reruns is task a's reruns at generation, each checked to be the position of one of its steps.
	reruns := func(t *testing.T, tx pgx.Tx, when string, generation uint64) []int64 {
		t.Helper()
		stored := readPlan(t, tx, planIssue, generation)
		a, ok := stored.TaskOf("a")
		if !ok {
			t.Fatalf("%s: the plan of %s at generation %d holds no task a", when, planIssue, generation)
		}
		for _, place := range a.Reruns {
			if !slices.ContainsFunc(stored.Steps["a"], func(s PlanStep) bool { return int64(s.Position) == place }) {
				t.Fatalf("%s: task a at generation %d keeps the rerun place %d in %v, which is no step of its line %+v: a rerun is never the merge or beyond the line",
					when, generation, place, a.Reruns, stored.Steps["a"])
			}
		}
		return a.Reruns
	}
	inTx(t, st, func(tx pgx.Tx) {
		putKeyedPlan(t, tx, 1, 1, slices.Clone(threeSteps)...)
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceMerge}, TaskRunning))
		const why = "a review was dismissed"
		must(t, records.SetTaskReruns(ctx, tx, planIssue, 1, "a", []int64{2, 3}, why))
		if got := reruns(t, tx, "(a) after the core's write", 1); !slices.Equal(got, []int64{2, 3}) {
			t.Fatalf("(a) task a reads back the reruns %v, want [2 3] as the core wrote them", got)
		}
		putOwnPullRequest(t, tx, PullRequestOpen)
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
		if got := reruns(t, tx, "(b) after the carried re-admission", 2); !slices.Equal(got, []int64{2, 3}) {
			t.Fatalf("(b) task a carried with its run reads the reruns %v, want [2 3]: a re-admission keeps the stale steps of the merge", got)
		}
		putKeyedPlan(t, tx, 2, 2, slices.Clone(threeSteps[:2])...)
		if got := reruns(t, tx, "(c) after a version that drops the reviewer's step", 2); !slices.Equal(got, []int64{2}) {
			t.Fatalf("(c) task a reads the reruns %v after a version that drops its step 3, want [2]", got)
		}
		if got := taskOf(t, tx, planIssue, 2, "a").RerunWhy; got != why {
			t.Fatalf("the remaining rerun is owed for %q, want %q", got, why)
		}
		putKeyedPlan(t, tx, 2, 3, slices.Clone(threeSteps[:1])...)
		var cleared bool
		must(t, tx.QueryRow(ctx, `select cardinality(reruns) = 0 and rerun_why is null from plan_tasks
			where issue = $1 and generation = 2 and task = 'a'`, planIssue).Scan(&cleared))
		if !cleared {
			t.Fatal("dropping the last rerun did not clear its stored reason")
		}
	})
}

// A stored task's reruns stay in line order through each writer (CHECK's S3OnMain item C3): the
// workflow core's save writes them as the core holds them (joinReruns builds them in line order),
// CarryPlan copies them to the next generation, and a new plan version keeps those its line still
// holds. The core runs the first of them first and each next one after it passed, so a task whose
// reruns read out of order would run a later step before an earlier one passed again.
//
// Its control: the record keeps what it is given and sorts nothing on read, so a writer that stored
// them out of order is what the check would see (the [3 2] write below reads back as [3 2]).
func TestATasksRerunsKeepLineOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	fourSteps := []PlanStep{
		{Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Role: "tester", Type: "testing", Agent: "tester"},
		{Role: "reviewer", Type: "review", Agent: "reviewer"},
		{Role: "checker", Type: "review", Agent: "checker"},
	}
	reruns := func(t *testing.T, tx pgx.Tx, generation uint64) []int64 {
		t.Helper()
		a, ok := readPlan(t, tx, planIssue, generation).TaskOf("a")
		if !ok {
			t.Fatalf("the plan of %s at generation %d holds no task a", planIssue, generation)
		}
		return a.Reruns
	}
	inLineOrder := func(places []int64) bool {
		return slices.IsSorted(places) && len(slices.Compact(slices.Clone(places))) == len(places)
	}
	inTx(t, st, func(tx pgx.Tx) {
		putKeyedPlan(t, tx, 1, 1, slices.Clone(fourSteps)...)
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceMerge}, TaskRunning))
		must(t, records.SetTaskReruns(ctx, tx, planIssue, 1, "a", []int64{2, 3, 4}, ""))
		if got := reruns(t, tx, 1); !inLineOrder(got) || !slices.Equal(got, []int64{2, 3, 4}) {
			t.Fatalf("after the core's write task a reads the reruns %v, want [2 3 4] in line order", got)
		}
		putOwnPullRequest(t, tx, PullRequestOpen)
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
		if got := reruns(t, tx, 2); !inLineOrder(got) || !slices.Equal(got, []int64{2, 3, 4}) {
			t.Fatalf("after the carried re-admission task a reads the reruns %v, want [2 3 4] in line order", got)
		}
		putKeyedPlan(t, tx, 2, 2, slices.Clone(fourSteps[:3])...)
		if got := reruns(t, tx, 2); !inLineOrder(got) || !slices.Equal(got, []int64{2, 3}) {
			t.Fatalf("after a version that drops step 4 task a reads the reruns %v, want [2 3] in line order", got)
		}
		must(t, records.SetTaskReruns(ctx, tx, planIssue, 2, "a", []int64{3, 2}, ""))
		if got := reruns(t, tx, 2); inLineOrder(got) || !slices.Equal(got, []int64{3, 2}) {
			t.Fatalf("the control: reruns written as [3 2] read back as %v, in line order %v; want [3 2], which the check reads as out of order", got, inLineOrder(got))
		}
	})
}

// A task whose plan_tasks.reruns is null has no reruns (INFRA-4192's c38-store-before-b): the
// column is nullable, as no added column may be not null before a switch, so each reader and writer
// of it takes a null as none. The store reads the task with no reruns and no error, a move that
// keeps the merge, a carried re-admission and a new plan version read and write it with no error and
// leave it with none, and the core's write over it reads back as written. The row is checked to be
// null before the read, so the read is of a null and not of the column's default '{}'. The same
// holds of why reruns are owed (rerun_why) and of the pull request the merge stands on
// (merge_pull), which are null on every row the preceding release writes: each reads as none, and
// the core's writes over them read back as written.
//
// With a not-null column the null write is refused, and with a reader that scans the column into a
// type that takes no null (its plant, s3-reruns-null-reader-plant.patch) the read fails.
func TestATaskWhoseRerunsAreNullHasNone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	threeSteps := []PlanStep{
		{Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Role: "tester", Type: "testing", Agent: "tester"},
		{Role: "reviewer", Type: "review", Agent: "reviewer"},
	}
	isNull := func(t *testing.T, tx pgx.Tx, generation uint64) bool {
		t.Helper()
		var null bool
		must(t, tx.QueryRow(ctx, `select reruns is null and rerun_why is null and merge_pull is null from plan_tasks
			where issue = $1 and generation = $2 and task = 'a'`, planIssue, int64(generation)).Scan(&null))
		return null
	}
	reruns := func(t *testing.T, tx pgx.Tx, when string, generation uint64) []int64 {
		t.Helper()
		a, ok := readPlan(t, tx, planIssue, generation).TaskOf("a")
		if !ok {
			t.Fatalf("%s: the plan of %s at generation %d holds no task a", when, planIssue, generation)
		}
		return a.Reruns
	}
	inTx(t, st, func(tx pgx.Tx) {
		putKeyedPlan(t, tx, 1, 1, slices.Clone(threeSteps)...)
		merge := TaskPlace{Kind: PlaceMerge}
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, merge, TaskRunning))
		if _, err := tx.Exec(ctx, `update plan_tasks set reruns = null where issue = $1 and generation = 1 and task = 'a'`, planIssue); err != nil {
			t.Fatalf("write a null plan_tasks.reruns: %v; want the column nullable", err)
		}
		if !isNull(t, tx, 1) {
			t.Fatal("task a's reruns at generation 1 are not null after the null write")
		}
		if a := taskOf(t, tx, planIssue, 1, "a"); len(a.Reruns) != 0 || a.RerunWhy != "" || a.MergePull != 0 {
			t.Fatalf("task a with null reruns, reason and merge pull reads the reruns %v owed for %q on #%d, want none", a.Reruns, a.RerunWhy, a.MergePull)
		}
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, merge, TaskRunning))
		if got := reruns(t, tx, "a move that keeps the merge", 1); len(got) != 0 {
			t.Fatalf("after a move that keeps the merge task a reads the reruns %v, want none", got)
		}
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
		if !isNull(t, tx, 2) {
			t.Fatal("the carried task a at generation 2 does not keep its null reruns")
		}
		if got := reruns(t, tx, "the carried re-admission", 2); len(got) != 0 {
			t.Fatalf("the carried task a reads the reruns %v, want none", got)
		}
		putKeyedPlan(t, tx, 2, 2, slices.Clone(threeSteps[:2])...)
		if got := reruns(t, tx, "a new version", 2); len(got) != 0 {
			t.Fatalf("after a new version task a reads the reruns %v, want none", got)
		}
		must(t, records.SetTaskReruns(ctx, tx, planIssue, 2, "a", []int64{2}, "a review was dismissed"))
		must(t, records.SetMergePull(ctx, tx, planIssue, 2, "a", 41))
		if a := taskOf(t, tx, planIssue, 2, "a"); !slices.Equal(a.Reruns, []int64{2}) || a.RerunWhy != "a review was dismissed" || a.MergePull != 41 {
			t.Fatalf("after the core's writes over nulls task a reads the reruns %v owed for %q on #%d, want [2] owed for %q on #41",
				a.Reruns, a.RerunWhy, a.MergePull, "a review was dismissed")
		}
	})
}

// A stop, or a move that leaves the running merge, ends a task's reruns and why they are owed; a
// move that keeps the task running at its merge keeps both. The pull request the merge stands on
// (merge_pull) ends with a stop or a move to any place but the merge, and a move that keeps the task
// at its merge keeps it, as the workflow core's save writes it before a move into the merge. The
// reason is read on the row itself, since the store reads no reason beside no reruns.
func TestATasksRerunsEndWithItsStopOrMoveOutOfTheMerge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	records := NewStore()
	merge := TaskPlace{Kind: PlaceMerge}
	step := TaskPlace{Kind: PlaceStep, Position: 1}
	for _, tc := range []struct {
		name      string
		write     func(pgx.Tx, TaskID) error
		place     TaskPlace
		state     TaskState
		want      []int64
		mergePull int
	}{
		{name: "stop at the merge", place: merge, state: TaskStopped, write: func(tx pgx.Tx, id TaskID) error {
			return records.StopTask(ctx, tx, id, "the owner stopped it")
		}},
		{name: "return to a step", place: step, state: TaskRunning, write: func(tx pgx.Tx, id TaskID) error {
			return records.MoveTask(ctx, tx, id, step, TaskRunning)
		}},
		{name: "return to no act", state: TaskWaiting, write: func(tx pgx.Tx, id TaskID) error {
			return records.MoveTask(ctx, tx, id, TaskPlace{}, TaskWaiting)
		}},
		{name: "stay running at the merge", place: merge, state: TaskRunning, want: []int64{2, 3}, mergePull: 41, write: func(tx pgx.Tx, id TaskID) error {
			return records.MoveTask(ctx, tx, id, merge, TaskRunning)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			inTx(t, st, func(tx pgx.Tx) {
				putKeyedPlan(t, tx, 1, 1,
					PlanStep{Role: "implementer", Type: "implementation", Agent: "implementer"},
					PlanStep{Role: "tester", Type: "testing", Agent: "tester"},
					PlanStep{Role: "reviewer", Type: "review", Agent: "reviewer"})
				id := taskOf(t, tx, planIssue, 1, "a").ID
				must(t, records.MoveTask(ctx, tx, id, merge, TaskRunning))
				must(t, records.PutReturnCounts(ctx, tx, planIssue, 1, "a", ReturnCounts{Pass: 3}))
				must(t, records.SetTaskReruns(ctx, tx, planIssue, 1, "a", []int64{2, 3}, "a review was dismissed"))
				must(t, records.SetMergePull(ctx, tx, planIssue, 1, "a", 41))
				since := planGivenAt
				must(t, records.SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitAgent, &since))
				if got := taskOf(t, tx, planIssue, 1, "a"); got.StepWait != StepWaitAgent || !slices.Equal(got.Reruns, []int64{2, 3}) ||
					got.RerunWhy != "a review was dismissed" || got.MergePull != 41 {
					t.Fatalf("the wait at the merge has wait %q and reruns %v owed for %q on #%d, want an agent wait and [2 3] owed for a dismissal on #41",
						got.StepWait, got.Reruns, got.RerunWhy, got.MergePull)
				}
				must(t, tc.write(tx, id))
				got := taskOf(t, tx, planIssue, 1, "a")
				if got.State != tc.state || got.Place != tc.place || got.Counts.Pass != 3 {
					t.Fatalf("task stands %s at %+v with pass %d, want %s at %+v with pass still 3", got.State, got.Place, got.Counts.Pass, tc.state, tc.place)
				}
				if !slices.Equal(got.Reruns, tc.want) || got.MergePull != tc.mergePull {
					t.Fatalf("task keeps reruns %v on #%d, want %v on #%d", got.Reruns, got.MergePull, tc.want, tc.mergePull)
				}
				var whyKept bool
				must(t, tx.QueryRow(ctx, `select rerun_why is not null from plan_tasks where issue = $1 and generation = 1 and task = 'a'`,
					planIssue).Scan(&whyKept))
				if whyKept != (len(tc.want) > 0) {
					t.Fatalf("the row keeps why its reruns were owed: %t, want %t, as it keeps its reruns", whyKept, len(tc.want) > 0)
				}
			})
		})
	}
}

// A move into the merge that leaves the task running there keeps the reruns, and why they are owed,
// that the workflow core's save wrote before it, as it keeps the pull request the merge stands on:
// the entry into the merge binds them itself where a reset before the merge left the approval no
// (the core's afterEntry; the final review of #11469 at 08819779, M1), and the save writes the
// binding before the move. A move into the merge that leaves the task done ends them (control), as
// does a move from one step to another.
func TestAMoveIntoTheMergeKeepsTheRerunsItsEntryBound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	records := NewStore()
	merge := TaskPlace{Kind: PlaceMerge}
	for _, tc := range []struct {
		name      string
		place     TaskPlace
		state     TaskState
		want      []int64
		mergePull int
	}{
		{name: "enter the merge running", place: merge, state: TaskRunning, want: []int64{1, 2}, mergePull: 41},
		{name: "control: enter the merge done", place: merge, state: TaskDone, mergePull: 41},
		{name: "control: move to another step", place: TaskPlace{Kind: PlaceStep, Position: 2}, state: TaskRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			inTx(t, st, func(tx pgx.Tx) {
				putKeyedPlan(t, tx, 1, 1,
					PlanStep{Role: "implementer", Type: "implementation", Agent: "implementer"},
					PlanStep{Role: "tester", Type: "testing", Agent: "tester"},
					PlanStep{Role: "reviewer", Type: "review", Agent: "reviewer"})
				id := taskOf(t, tx, planIssue, 1, "a").ID
				must(t, records.MoveTask(ctx, tx, id, TaskPlace{Kind: PlaceStep, Position: 3}, TaskRunning))
				must(t, records.SetTaskReruns(ctx, tx, planIssue, 1, "a", []int64{1, 2}, "a new commit was pushed"))
				must(t, records.SetMergePull(ctx, tx, planIssue, 1, "a", 41))
				must(t, records.MoveTask(ctx, tx, id, tc.place, tc.state))
				got := taskOf(t, tx, planIssue, 1, "a")
				if got.State != tc.state || got.Place != tc.place {
					t.Fatalf("task stands %s at %+v, want %s at %+v", got.State, got.Place, tc.state, tc.place)
				}
				wantWhy := ""
				if len(tc.want) > 0 {
					wantWhy = "a new commit was pushed"
				}
				if !slices.Equal(got.Reruns, tc.want) || got.RerunWhy != wantWhy || got.MergePull != tc.mergePull {
					t.Fatalf("task keeps reruns %v owed for %q on #%d, want %v owed for %q on #%d",
						got.Reruns, got.RerunWhy, got.MergePull, tc.want, wantWhy, tc.mergePull)
				}
			})
		})
	}
}
