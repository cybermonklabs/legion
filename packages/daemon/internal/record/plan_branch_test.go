package record

import (
	"context"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// putTasks puts version of the plan of issue at generation, giving one waiting task of each id with
// no step.
func putTasks(t *testing.T, tx pgx.Tx, issue string, generation uint64, version int, ids ...string) {
	t.Helper()
	v := PlanVersion{Issue: issue, Generation: generation, Version: version, ArtifactID: planAuthor, Source: PlanSourceOwner,
		GivenBy: planOwner, GivenAt: planGivenAt.Add(time.Duration(version) * time.Minute)}
	var tasks []PlanTask
	for _, id := range ids {
		tasks = append(tasks, PlanTask{Issue: issue, Generation: generation, Task: id, PlanVersion: version, BlockText: "Do " + id + ".", State: TaskWaiting})
	}
	putPlan(t, tx, v, tasks, nil)
}

// assign is the branch AssignTaskBranch gives task.
func assign(t *testing.T, tx pgx.Tx, issue string, generation uint64, task string) string {
	t.Helper()
	branch, err := NewStore().AssignTaskBranch(context.Background(), tx, taskOf(t, tx, issue, generation, task).ID)
	if err != nil {
		t.Fatalf("assign the branch of task %s of %s at generation %d: %v", task, issue, generation, err)
	}
	return branch
}

// removeTask stops task and deletes it, as a later version that removes a running task does.
func removeTask(t *testing.T, tx pgx.Tx, issue string, generation uint64, task string) {
	t.Helper()
	must(t, NewStore().StopTask(context.Background(), tx, taskOf(t, tx, issue, generation, task).ID, "task "+task+" was removed by a later version"))
	must(t, NewStore().DeleteTasks(context.Background(), tx, issue, generation, []string{task}))
}

// taskOf is task of the plan of issue at generation as Plan reads it.
func taskOf(t *testing.T, tx pgx.Tx, issue string, generation uint64, task string) PlanTask {
	t.Helper()
	stored, ok := readPlan(t, tx, issue, generation).TaskOf(task)
	if !ok {
		t.Fatalf("the plan of %s at generation %d holds no task %s", issue, generation, task)
	}
	return stored
}

// releaseBefore applies every embedded migration below version, recording each version as the
// store does and widening the version column at the first timestamped migration.
func releaseBefore(t *testing.T, version int) *store.Store {
	t.Helper()
	ctx := context.Background()
	st := emptyStore(t)
	all, err := migrations.All()
	must(t, err)
	widened := false
	for _, migration := range all {
		if migration.Version >= version {
			break
		}
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, migration.SQL); err != nil {
				return err
			}
			if migration.Version > math.MaxInt32 && !widened {
				if _, err := tx.Exec(ctx, "alter table schema_version alter column version type bigint"); err != nil {
					return err
				}
				widened = true
			}
			_, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version)
			return err
		}); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	return st
}

// releaseBeforeTheTaskCopies is a store on a database of its own that the release before the task
// copies wrote, as the deploy of this release leaves it. Every embedded migration below
// migrations.TaskCopies is applied with its version row, as store.apply applies it, with the version
// column widened at the first timestamped one, as internal/daemon's preEntryStore does. Then the
// plan of planIssue at generation 1 is written in that release's columns, which name no branch:
// version 1 of task a alone, running at its first step, which works on the issue's branch and its
// pull request. Migrate then runs as the deploy runs it. The test writes no row of plan_branches,
// so each name the generation gave is a name the migration gave.
func releaseBeforeTheTaskCopies(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	st := releaseBefore(t, migrations.TaskCopies)
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, 1, 1, 'owner', $2, $3, $4)`, planIssue, planAuthor, string(planOwner), planGivenAt)
		must(t, err)
		_, err = tx.Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
			values ($1, 1, 'a', 1, 'Do a.', 'running', 'step', 1)`, planIssue)
		must(t, err)
	})
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the release before's database through the task copies: %v", err)
	}
	return st
}

// The first task of an issue to start takes the issue's own branch, so an issue whose plan has one
// task works on the branch it always had, and each other task takes the issue's branch, a dot and
// its slug: a short lower-case id is its own slug, any other id a hash of it. A task asked again
// answers the branch it holds, and a task the plan does not hold is refused, naming it.
func TestTheFirstTaskToStartTakesTheIssuesBranch(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		putTasks(t, tx, planIssue, 1, 1, "a", "b", "Task C")
		a := assign(t, tx, planIssue, 1, "a")
		b := assign(t, tx, planIssue, 1, "b")
		c := assign(t, tx, planIssue, 1, "Task C")
		again := assign(t, tx, planIssue, 1, "b")
		if a != "legion/LEGION-208" || b != "legion/LEGION-208.b" || !strings.HasPrefix(c, "legion/LEGION-208.t-") || again != b {
			t.Fatalf("a=%q b=%q c=%q again=%q", a, b, c, again)
		}
		if got := taskOf(t, tx, planIssue, 1, "b").Branch; got != b {
			t.Fatalf("task b's row holds branch %q, want %q", got, b)
		}
	})
	if err := store.Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		putTasks(t, tx, planIssue, 1, 2, "a", "b", "Task C", "z")
		removed := taskOf(t, tx, planIssue, 1, "z").ID
		if err := NewStore().DeleteTasks(ctx, tx, planIssue, 1, []string{"z"}); err != nil {
			return err
		}
		_, err := NewStore().AssignTaskBranch(ctx, tx, removed)
		return err
	}); err == nil || !strings.Contains(err.Error(), "z") {
		t.Fatalf("the branch of a task the plan does not hold = %v, want a refusal naming it", err)
	}
}

// A task whose row holds no branch is a task of the release before this one, or an issue with no
// plan rows, and it works on the issue's own branch.
func TestATaskThatRanAtTheReleaseReadsTheIssuesBranch(t *testing.T) {
	t.Parallel()
	task := PlanTask{Issue: "ACME-1", Task: "default"}
	if got := task.BranchOf("ACME-1"); got != "legion/ACME-1" {
		t.Fatalf("BranchOf = %q", got)
	}
	task.Branch = "legion/ACME-1.b"
	if got := task.BranchOf("ACME-1"); got != "legion/ACME-1.b" {
		t.Fatalf("BranchOf of a stored branch = %q", got)
	}
}

// A task that the release before started holds no branch on its row and works on the issue's own
// branch, so no task this release starts beside it takes that branch.
func TestATaskStartedBeforeThisReleaseKeepsTheIssuesBranch(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: planIssue, Generation: 1, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: TaskRunning},
			{Issue: planIssue, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: TaskWaiting},
		}, nil)
		if b := assign(t, tx, planIssue, 1, "b"); b != "legion/LEGION-208.b" {
			t.Fatalf("task b beside a task the release before started took %q, want legion/LEGION-208.b", b)
		}
	})
}

// A branch given to a task of a generation is never given to another task of it: GitHub keeps the
// branch and its commits after the task that held it was stopped and removed. So a task that starts
// after the first task to start was removed does not take the issue's branch, and the removed task's
// id, given again, takes its slug's branch, which no task had. A task that the release before ran
// holds no branch on its row, and it worked on the issue's branch and its pull request; the
// migration gives that branch to its generation as to the one task of a plan of one. So once a later
// version removes it, a later version of two tasks gives neither of them the issue's branch, and a
// later version of one task gives that task the issue's branch, since a plan of one task works on
// the issue's branch.
//
// The control: the migration without its insert into plan_branches, where task b of the later
// version of b and c takes legion/LEGION-208, with the commits and the open pull request of the
// removed task a.
func TestATaskThatStartsAfterTheFirstWasRemovedTakesNotTheIssuesBranch(t *testing.T) {
	t.Parallel()
	type start struct{ task, branch, why string }
	type later struct {
		gives  []string
		starts []start
	}
	for _, tc := range []struct {
		name string
		// plan is a store whose plan of planIssue at generation 1 holds task a at version 1, which
		// works on legion/LEGION-208.
		plan  func(t *testing.T) *store.Store
		after []later
	}{
		{
			name: "a task of this release, beside b",
			plan: func(t *testing.T) *store.Store {
				st := migratedStore(t)
				inTx(t, st, func(tx pgx.Tx) {
					putTasks(t, tx, planIssue, 1, 1, "a", "b")
					if a := assign(t, tx, planIssue, 1, "a"); a != "legion/LEGION-208" {
						t.Fatalf("task a took %q, want the issue's branch", a)
					}
				})
				return st
			},
			after: []later{
				{starts: []start{{"b", "legion/LEGION-208.b", "it started after task a was removed, and the issue's branch went to task a"}}},
				{gives: []string{"a"}, starts: []start{{"a", "legion/LEGION-208.a", "it is task a, given again after it was removed, and its slug's branch went to no task"}}},
			},
		},
		{
			name: "a task of the release before, then a version of b and c",
			plan: releaseBeforeTheTaskCopies,
			after: []later{{gives: []string{"b", "c"}, starts: []start{
				{"b", "legion/LEGION-208.b", "the issue's branch holds the commits and the pull request of task a, which the release before ran, and a plan of two tasks gives it to neither"},
				{"c", "legion/LEGION-208.c", "the issue's branch went to task a, and legion/LEGION-208.b to task b"},
			}}},
		},
		{
			name: "a task of the release before, then a version of one task",
			plan: releaseBeforeTheTaskCopies,
			after: []later{{gives: []string{"b"}, starts: []start{
				{"b", "legion/LEGION-208", "the one task of a later version of a plan of one goes on on the issue's branch and its pull request"},
			}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := tc.plan(t)
			inTx(t, st, func(tx pgx.Tx) {
				removeTask(t, tx, planIssue, 1, "a")
				version := 1
				for _, v := range tc.after {
					if v.gives != nil {
						version++
						putTasks(t, tx, planIssue, 1, version, v.gives...)
					}
					for _, s := range v.starts {
						if got := assign(t, tx, planIssue, 1, s.task); got != s.branch {
							t.Fatalf("task %s took %q, want %s: %s", s.task, got, s.branch, s.why)
						}
					}
				}
			})
		})
	}
}

// An id whose task held its slug's branch and was removed, given again by a later version, is a new
// task, and takes the next give of its slug: the removed task's branch and its commits stay its own.
func TestARemovedIdThatComesBackTakesANewName(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		putTasks(t, tx, planIssue, 1, 1, "a", "b")
		assign(t, tx, planIssue, 1, "a")
		if b := assign(t, tx, planIssue, 1, "b"); b != "legion/LEGION-208.b" {
			t.Fatalf("task b took %q, want legion/LEGION-208.b", b)
		}
		removeTask(t, tx, planIssue, 1, "b")
		putTasks(t, tx, planIssue, 1, 2, "b")
		if b := assign(t, tx, planIssue, 1, "b"); b != "legion/LEGION-208.b.2" {
			t.Fatalf("task b, given again after it was removed, took %q, want legion/LEGION-208.b.2: legion/LEGION-208.b went to the removed task", b)
		}
	})
}

// A carried copy of a generation keeps a running task's branch, the needs whose join conflicted and
// every name the generation gave, since the carried run goes on in its working copies. The copy that
// starts the plan from its start keeps no task's branch and no name, so task a, the first task of
// that generation to start, takes the issue's branch again.
func TestACarriedTaskKeepsItsBranch(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) {
		putTasks(t, tx, planIssue, 1, 1, "a", "b")
		must(t, NewStore().MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{}, TaskRunning))
		assign(t, tx, planIssue, 1, "a")
		must(t, NewStore().SetJoinResult(ctx, tx, planIssue, 1, "a", []string{"c"}, false))
		assign(t, tx, planIssue, 1, "b")
		removeTask(t, tx, planIssue, 1, "b")
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, false))
	})
	inTx(t, st, func(tx pgx.Tx) {
		carried := taskOf(t, tx, planIssue, 2, "a")
		if carried.Branch != "legion/LEGION-208" || !reflect.DeepEqual(carried.JoinConflicts, []string{"c"}) {
			t.Fatalf("the carried task a holds branch %q and join conflicts %v, want legion/LEGION-208 and [c]", carried.Branch, carried.JoinConflicts)
		}
		reset := taskOf(t, tx, planIssue, 3, "a")
		if reset.Branch != "" || reset.JoinConflicts != nil {
			t.Fatalf("task a of the plan started again holds branch %q and join conflicts %v, want neither", reset.Branch, reset.JoinConflicts)
		}
		putTasks(t, tx, planIssue, 2, 2, "b")
		if b := assign(t, tx, planIssue, 2, "b"); b != "legion/LEGION-208.b.2" {
			t.Fatalf("task b given again in the carried generation took %q, want legion/LEGION-208.b.2: the removed task b took legion/LEGION-208.b before the carry", b)
		}
		if a := assign(t, tx, planIssue, 3, "a"); a != "legion/LEGION-208" {
			t.Fatalf("the first task to start in the generation started from its start took %q, want the issue's branch", a)
		}
	})
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return NewStore().SetJoinResult(ctx, tx, planIssue, 1, "z", []string{"c"}, false)
	}); err == nil || !strings.Contains(err.Error(), "z") {
		t.Fatalf("the join conflicts of a task the plan does not hold = %v, want a refusal naming it", err)
	}
}

// Two tasks of one issue that start at one time in two transactions never both take the issue's
// branch: the second waits for the first, then takes its own slug's branch. Without the wait both
// read the issue's branch as free, and the second fails on the first's name.
func TestTwoTasksThatStartAtOnceNeverShareTheIssuesBranch(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) { putTasks(t, tx, planIssue, 1, 1, "a", "b") })
	first, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = first.Rollback(ctx) }() // a no-op once the transaction commits
	if a := assign(t, first, planIssue, 1, "a"); a != "legion/LEGION-208" {
		t.Fatalf("task a took %q, want the issue's branch", a)
	}
	type answer struct {
		branch string
		err    error
	}
	second := make(chan answer, 1)
	go func() {
		var got answer
		got.err = store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			got.branch, err = NewStore().AssignTaskBranch(ctx, tx, taskOf(t, tx, planIssue, 1, "b").ID)
			return err
		})
		second <- got
	}()
	select {
	case got := <-second:
		t.Fatalf("task b's start answered %q, %v while task a's was open, want it to wait", got.branch, got.err)
	case <-time.After(500 * time.Millisecond):
	}
	must(t, first.Commit(ctx))
	got := testwait.Receive(t, "task b's start to return", second)
	if got.err != nil || got.branch != "legion/LEGION-208.b" {
		t.Fatalf("task b's start = %q, %v; want legion/LEGION-208.b", got.branch, got.err)
	}
}

// A plan of one task goes on on the issue's own branch when a later version replaces
// its stopped task with one task of another id: the version deletes the stopped task and writes the
// one it gives (the workflow's writeVersion), and that task takes legion/<KEY> though the
// generation gave it to the stopped task, so it works on the branch and the pull request the issue
// always had. A version that then adds a task beside it makes a plan of several, and the added task
// takes its own slug's branch.
//
// The fault: the replacing task of a plan of one takes legion/<KEY>.b, a branch no task of the
// issue had, and leaves the issue's branch and its pull request. The control: AssignTaskBranch that
// never gives a name twice in a generation, whatever the plan, where b takes legion/LEGION-208.b.
func TestTheTaskThatReplacesThePlansOneStoppedTaskTakesTheIssuesBranch(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) {
		putTasks(t, tx, planIssue, 1, 1, "a")
		must(t, NewStore().MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{}, TaskRunning))
		if a := assign(t, tx, planIssue, 1, "a"); a != "legion/LEGION-208" {
			t.Fatalf("task a, the one task of the plan, took %q, want the issue's branch", a)
		}
		removeTask(t, tx, planIssue, 1, "a")
		putTasks(t, tx, planIssue, 1, 2, "b")
		if b := assign(t, tx, planIssue, 1, "b"); b != "legion/LEGION-208" {
			t.Fatalf("task b, which a later version of the plan of one task gave in place of the stopped task a, took %q, want legion/LEGION-208: a plan of one task goes on on the issue's branch", b)
		}
		if got := taskOf(t, tx, planIssue, 1, "b").Branch; got != "legion/LEGION-208" {
			t.Fatalf("task b's row holds branch %q, want legion/LEGION-208", got)
		}
		putTasks(t, tx, planIssue, 1, 3, "c")
		if c := assign(t, tx, planIssue, 1, "c"); c != "legion/LEGION-208.c" {
			t.Fatalf("task c, which a later version added beside task b, took %q, want legion/LEGION-208.c: b holds the issue's branch", c)
		}
	})
}

// A next change starts from the work an earlier generation merged, and GitHub keeps each branch that
// generation gave at the head it stood at then, a head the merge left behind. So a task of a next
// change takes no name an earlier generation of the issue gave, and its branch is made anew at its
// base: b, whose slug's branch, the issue's branch and .b, went to b at generation 1, takes
// that name and .2 at generation 2. The first task to start still takes the issue's own
// branch, which the next change's issue_branch row moves to the head of its base. A generation that
// is no next change, a re-admission's, gives the names as before, and b takes the .b branch
// again.
//
// The fault it catches is the next change's task handed the .b branch, which stands where
// generation 1 left it (its control: the same plan at a generation that is no next change).
func TestANextChangesTaskTakesNoNameAnEarlierGenerationGave(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		nextChange uint64
		b          string
	}{
		{name: "a next change", nextChange: 2, b: "legion/LEGION-208.b.2"},
		{name: "a re-admission", b: "legion/LEGION-208.b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			inTx(t, st, func(tx pgx.Tx) {
				issue := issueFixture(planIssue)
				issue.Generation, issue.NextChange = 2, tc.nextChange
				must(t, writeIssue(ctx, tx, NewStore(), issue))
				putTasks(t, tx, planIssue, 1, 1, "a", "b")
				assign(t, tx, planIssue, 1, "a")
				if b := assign(t, tx, planIssue, 1, "b"); b != "legion/LEGION-208.b" {
					t.Fatalf("premise: task b of generation 1 took %q, want legion/LEGION-208.b", b)
				}
				putTasks(t, tx, planIssue, 2, 1, "a", "b")
				if a := assign(t, tx, planIssue, 2, "a"); a != "legion/LEGION-208" {
					t.Fatalf("task a, the first task of generation 2 to start, took %q, want the issue's branch", a)
				}
				if b := assign(t, tx, planIssue, 2, "b"); b != tc.b {
					t.Fatalf("task b of generation 2 took %q, want %s", b, tc.b)
				}
			})
		})
	}
}

// A re-admission after a next change gives no name a generation before that change gave: GitHub
// keeps those branches at the heads the change's merge left behind, as it does through the change
// itself. The re-admission clears the open change (Issue.NextChange), and the issue keeps which
// generation its newest next change opened. So b, which took the .b branch at generation 1
// and the .b.2 branch at generation 2, the next change, takes the .b.2 branch again at
// generation 3, the re-admission, as a re-admission gives a task the name it held before; a, the
// first task to start, takes the issue's own branch.
//
// The fault it catches is the re-admission's b handed the .b branch, which stands at
// generation 1's head from before the merge (its control: AssignTaskBranch counting the earlier
// generations' names only while issues.next_change names the generation, which the re-admission
// cleared).
func TestAReadmissionAfterANextChangeTakesNoNameTheGenerationsBeforeTheChangeGave(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) {
		issue := issueFixture(planIssue)
		issue.Generation = 1
		must(t, writeIssue(ctx, tx, NewStore(), issue))
		putTasks(t, tx, planIssue, 1, 1, "a", "b")
		assign(t, tx, planIssue, 1, "a")
		if b := assign(t, tx, planIssue, 1, "b"); b != "legion/LEGION-208.b" {
			t.Fatalf("premise: task b of generation 1 took %q, want legion/LEGION-208.b", b)
		}
		issue.Generation, issue.NextChange = 2, 2
		must(t, writeIssue(ctx, tx, NewStore(), issue))
		putTasks(t, tx, planIssue, 2, 1, "a", "b")
		assign(t, tx, planIssue, 2, "a")
		if b := assign(t, tx, planIssue, 2, "b"); b != "legion/LEGION-208.b.2" {
			t.Fatalf("premise: task b of generation 2, the next change, took %q, want legion/LEGION-208.b.2", b)
		}
		issue.Generation, issue.NextChange = 3, 0
		must(t, writeIssue(ctx, tx, NewStore(), issue))
		putTasks(t, tx, planIssue, 3, 1, "a", "b")
		if a := assign(t, tx, planIssue, 3, "a"); a != "legion/LEGION-208" {
			t.Fatalf("task a, the first task of generation 3 to start, took %q, want the issue's branch", a)
		}
		if b := assign(t, tx, planIssue, 3, "b"); b != "legion/LEGION-208.b.2" {
			t.Fatalf("task b of generation 3, the re-admission after the next change, took %q, want legion/LEGION-208.b.2", b)
		}
	})
}
