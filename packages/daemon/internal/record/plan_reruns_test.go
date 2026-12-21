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

// A re-admission carries a task's reruns only where its own pull request stands open: the reruns
// were owed against that pull request's approval, and the re-admission's clear deletes every row
// of the issue that is not open (clearPullRequests), so a closed or merged one, or none, takes the
// reruns with it (CarryPlan, keepOpenReruns). The open case is the control: its reruns are carried.
// The fault it catches is a carry that copies the reruns whatever the own pull request's state, so
// the new generation starts a stale step for a pull request the record no longer holds, told no
// reason (the core's oweCarriedReruns reads the loaded pull request's ResetWhy).
func TestACarriedTaskKeepsItsRerunsOnlyWhileItsOwnPullRequestIsOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	for _, tc := range []struct {
		name  string
		state PullRequestState
		none  bool
		want  []int64
	}{
		{name: "open", state: PullRequestOpen, want: []int64{2, 3}},
		{name: "closed unmerged", state: PullRequestClosed},
		{name: "merged", state: PullRequestMerged},
		{name: "no pull request", none: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			inTx(t, st, func(tx pgx.Tx) {
				putKeyedPlan(t, tx, 1, 1,
					PlanStep{Role: "implementer", Type: "implementation", Agent: "implementer"},
					PlanStep{Role: "tester", Type: "testing", Agent: "tester"},
					PlanStep{Role: "reviewer", Type: "review", Agent: "reviewer"})
				if tc.none {
					issue := issueFixture(planIssue)
					issue.Generation = 1
					must(t, writeIssue(ctx, tx, records, issue))
				} else {
					putOwnPullRequest(t, tx, tc.state)
				}
				must(t, records.SetTaskReruns(ctx, tx, planIssue, 1, "a", []int64{2, 3}))
				must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
				a, ok := readPlan(t, tx, planIssue, 2).TaskOf("a")
				if !ok || !slices.Equal(a.Reruns, tc.want) {
					t.Fatalf("task a carried to generation 2 with its own pull request %s reads the reruns %v (found %t), want %v",
						tc.name, a.Reruns, ok, tc.want)
				}
				if old, _ := readPlan(t, tx, planIssue, 1).TaskOf("a"); !slices.Equal(old.Reruns, []int64{2, 3}) {
					t.Fatalf("the carry changed the reruns of the generation it leaves to %v, want [2 3]", old.Reruns)
				}
			})
		})
	}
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
		must(t, records.SetTaskReruns(ctx, tx, planIssue, 1, "a", []int64{2, 3}))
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
		must(t, records.SetTaskReruns(ctx, tx, planIssue, 1, "a", []int64{2, 3, 4}))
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
		must(t, records.SetTaskReruns(ctx, tx, planIssue, 2, "a", []int64{3, 2}))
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
// null before the read, so the read is of a null and not of the column's default '{}'.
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
		must(t, tx.QueryRow(ctx, `select reruns is null from plan_tasks where issue = $1 and generation = $2 and task = 'a'`,
			planIssue, int64(generation)).Scan(&null))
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
		if got := reruns(t, tx, "a null read", 1); len(got) != 0 {
			t.Fatalf("task a with null reruns reads the reruns %v, want none", got)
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
		must(t, records.SetTaskReruns(ctx, tx, planIssue, 2, "a", []int64{2}))
		if got := reruns(t, tx, "the core's write over a null", 2); !slices.Equal(got, []int64{2}) {
			t.Fatalf("after the core's write of [2] over a null task a reads the reruns %v, want [2]", got)
		}
	})
}

func TestATasksRerunsEndWithItsStopOrMoveOutOfTheMerge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	records := NewStore()
	merge := TaskPlace{Kind: PlaceMerge}
	step := TaskPlace{Kind: PlaceStep, Position: 1}
	for _, tc := range []struct {
		name  string
		write func(pgx.Tx, TaskID) error
		place TaskPlace
		state TaskState
		want  []int64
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
		{name: "stay running at the merge", place: merge, state: TaskRunning, want: []int64{2, 3}, write: func(tx pgx.Tx, id TaskID) error {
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
				must(t, records.SetTaskReruns(ctx, tx, planIssue, 1, "a", []int64{2, 3}))
				since := planGivenAt
				must(t, records.SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitAgent, &since))
				if got := taskOf(t, tx, planIssue, 1, "a"); got.StepWait != StepWaitAgent || !slices.Equal(got.Reruns, []int64{2, 3}) {
					t.Fatalf("the wait at the merge has wait %q and reruns %v, want an agent wait and [2 3]", got.StepWait, got.Reruns)
				}
				must(t, tc.write(tx, id))
				got := taskOf(t, tx, planIssue, 1, "a")
				if got.State != tc.state || got.Place != tc.place || got.Counts.Pass != 3 {
					t.Fatalf("task stands %s at %+v with pass %d, want %s at %+v with pass still 3", got.State, got.Place, got.Counts.Pass, tc.state, tc.place)
				}
				if !slices.Equal(got.Reruns, tc.want) {
					t.Fatalf("task keeps reruns %v, want %v", got.Reruns, tc.want)
				}
			})
		})
	}
}
