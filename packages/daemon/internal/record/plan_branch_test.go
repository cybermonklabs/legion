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

func assign(t *testing.T, tx pgx.Tx, issue string, generation uint64, task string) string {
	t.Helper()
	branch, err := NewStore().AssignTaskBranch(context.Background(), tx, taskOf(t, tx, issue, generation, task).ID)
	if err != nil {
		t.Fatalf("assign the branch of task %s of %s at generation %d: %v", task, issue, generation, err)
	}
	return branch
}

func removeTask(t *testing.T, tx pgx.Tx, issue string, generation uint64, task string) {
	t.Helper()
	must(t, NewStore().StopTask(context.Background(), tx, taskOf(t, tx, issue, generation, task).ID, "task "+task+" was removed by a later version"))
	must(t, NewStore().DeleteTasks(context.Background(), tx, issue, generation, []string{task}))
}

func taskOf(t *testing.T, tx pgx.Tx, issue string, generation uint64, task string) PlanTask {
	t.Helper()
	stored, ok := readPlan(t, tx, issue, generation).TaskOf(task)
	if !ok {
		t.Fatalf("the plan of %s at generation %d holds no task %s", issue, generation, task)
	}
	return stored
}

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

func TestATaskThatStartsAfterTheFirstWasRemovedTakesNotTheIssuesBranch(t *testing.T) {
	t.Parallel()
	type start struct{ task, branch, why string }
	type later struct {
		gives  []string
		starts []start
	}
	for _, tc := range []struct {
		name  string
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

func TestTwoTasksThatStartAtOnceNeverShareTheIssuesBranch(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	inTx(t, st, func(tx pgx.Tx) { putTasks(t, tx, planIssue, 1, 1, "a", "b") })
	first, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = first.Rollback(ctx) }()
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
	holderPID := int32(first.Conn().PgConn().PID())
	testwait.Eventually(t, "task b's start to wait behind task a's transaction", func() bool {
		select {
		case got := <-second:
			t.Fatalf("task b's start answered %q, %v while task a's was open, want it to wait", got.branch, got.err)
		default:
		}
		var waiting bool
		must(t, st.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and $1::int = any(pg_blocking_pids(pid)))`, holderPID).Scan(&waiting))
		return waiting
	})
	must(t, first.Commit(ctx))
	got := testwait.Receive(t, "task b's start to return", second)
	if got.err != nil || got.branch != "legion/LEGION-208.b" {
		t.Fatalf("task b's start = %q, %v; want legion/LEGION-208.b", got.branch, got.err)
	}
}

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
