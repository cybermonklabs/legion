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

func TestTaskBranchesDoNotDependOnStartOrder(t *testing.T) {
	st := migratedStore(t)
	for generation, order := range [][]string{{"a", "default", "b"}, {"b", "a", "default"}, {"default"}} {
		inTx(t, st, func(tx pgx.Tx) {
			gen := uint64(generation + 1)
			putTasks(t, tx, planIssue, gen, 1, order...)
			for _, id := range order {
				want := "legion/LEGION-208." + id
				if id == "default" {
					want = "legion/LEGION-208"
				}
				if got := assign(t, tx, planIssue, gen, id); got != want {
					t.Errorf("generation %d, start order %v: task %q took %q, want %q", gen, order, id, got, want)
				}
			}
		})
	}
}

func TestDefaultTaskRefusesBranchAlreadyHeldByLegacyTask(t *testing.T) {
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		putTasks(t, tx, planIssue, 1, 1, "legacy", "default")
		_, err := tx.Exec(t.Context(), `update plan_tasks set branch = 'legion/LEGION-208' where issue = $1 and task = 'legacy'`, planIssue)
		must(t, err)
		branch, err := NewStore().AssignTaskBranch(t.Context(), tx, taskOf(t, tx, planIssue, 1, "default").ID)
		if branch != "" || err == nil || !strings.Contains(err.Error(), "legion/LEGION-208") || !strings.Contains(err.Error(), "legacy") {
			t.Errorf("assign default = (%q, %v), want a refusal naming the held ref and its holder", branch, err)
		}
		if stored := taskOf(t, tx, planIssue, 1, "legacy").Branch; stored != "legion/LEGION-208" {
			t.Errorf("legacy task moved to %q", stored)
		}
	})
}

func TestTaskBranchPredictionDefersToStoredBranches(t *testing.T) {
	issue := Issue{Key: planIssue, Repo: "acme/widgets"}
	plan := StoredPlan{Tasks: []PlanTask{
		{Task: "legacy", Branch: "legion/LEGION-208", State: TaskRunning},
		{Task: "numbered", Branch: "legion/LEGION-208.numbered.2", State: TaskRunning},
		{Task: "default", State: TaskWaiting},
		{Task: "waiting", State: TaskWaiting},
	}}
	for branch, want := range map[string]string{
		"legion/LEGION-208":            "legacy",
		"legion/LEGION-208.numbered.2": "numbered",
		"legion/LEGION-208.waiting":    "waiting",
		"legion/LEGION-208.numbered":   "",
		"legion/LEGION-208.join":       "",
	} {
		if got, ok := plan.TaskOfBranch(issue, issue.Repo, branch); got != want || ok != (want != "") {
			t.Errorf("TaskOfBranch(%q) = (%q, %v), want (%q, %v)", branch, got, ok, want, want != "")
		}
	}
}

func TestTaskBranchRefusesUnknownTask(t *testing.T) {
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		putTasks(t, tx, planIssue, 1, 1, "a", "b", "Task C")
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

func TestAnAssignedLegacyTaskKeepsTheIssuesBranch(t *testing.T) {
	st := releaseBeforeTheTaskCopies(t)
	inTx(t, st, func(tx pgx.Tx) {
		if got := assign(t, tx, planIssue, 1, "a"); got != "legion/LEGION-208" {
			t.Fatalf("the legacy task moved to %q, want its original issue branch", got)
		}
	})
}

func TestRemovedTaskIDReusesItsBranchName(t *testing.T) {
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		putTasks(t, tx, planIssue, 1, 1, "a", "b")
		assign(t, tx, planIssue, 1, "a")
		if b := assign(t, tx, planIssue, 1, "b"); b != "legion/LEGION-208.b" {
			t.Fatalf("task b took %q, want legion/LEGION-208.b", b)
		}
		removeTask(t, tx, planIssue, 1, "b")
		putTasks(t, tx, planIssue, 1, 2, "b")
		if b := assign(t, tx, planIssue, 1, "b"); b != "legion/LEGION-208.b" {
			t.Fatalf("task b, given again after removal, took %q, want legion/LEGION-208.b", b)
		}
	})
}

// Carry keeps the task's written branch even when it does not match the fixed name.
func TestACarriedTaskKeepsItsBranch(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) {
		putTasks(t, tx, planIssue, 1, 1, "a", "b")
		_, err := tx.Exec(ctx, `update plan_tasks set branch = 'legion/LEGION-208.a.2'
			where issue = $1 and generation = 1 and task = 'a'`, planIssue)
		must(t, err)
		must(t, NewStore().SetJoinResult(ctx, tx, planIssue, 1, "a", []string{"c"}, false))
		assign(t, tx, planIssue, 1, "b")
		removeTask(t, tx, planIssue, 1, "b")
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, false))
	})
	inTx(t, st, func(tx pgx.Tx) {
		carried := taskOf(t, tx, planIssue, 2, "a")
		if carried.Branch != "legion/LEGION-208.a.2" || !reflect.DeepEqual(carried.JoinConflicts, []string{"c"}) {
			t.Fatalf("the carried task a holds branch %q and join conflicts %v, want legion/LEGION-208.a.2 and [c]", carried.Branch, carried.JoinConflicts)
		}
		reset := taskOf(t, tx, planIssue, 3, "a")
		if reset.Branch != "" || reset.JoinConflicts != nil {
			t.Fatalf("task a of the plan started again holds branch %q and join conflicts %v, want neither", reset.Branch, reset.JoinConflicts)
		}
		putTasks(t, tx, planIssue, 2, 2, "b")
		if b := assign(t, tx, planIssue, 2, "b"); b != "legion/LEGION-208.b" {
			t.Fatalf("task b given again in the carried generation took %q, want legion/LEGION-208.b", b)
		}
		if a := assign(t, tx, planIssue, 3, "a"); a != "legion/LEGION-208.a" {
			t.Fatalf("the new task a took %q, want legion/LEGION-208.a", a)
		}
	})
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return NewStore().SetJoinResult(ctx, tx, planIssue, 1, "z", []string{"c"}, false)
	}); err == nil || !strings.Contains(err.Error(), "z") {
		t.Fatalf("the join conflicts of a task the plan does not hold = %v, want a refusal naming it", err)
	}
}

func TestConcurrentStartsGetTheirFixedBranches(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) { putTasks(t, tx, planIssue, 1, 1, "a", "b") })
	first, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = first.Rollback(ctx) }() // a no-op once the transaction commits
	if a := assign(t, first, planIssue, 1, "a"); a != "legion/LEGION-208.a" {
		t.Fatalf("task a took %q, want legion/LEGION-208.a", a)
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
	got := <-second
	if got.err != nil || got.branch != "legion/LEGION-208.b" {
		t.Fatalf("task b's start = %q, %v; want legion/LEGION-208.b", got.branch, got.err)
	}
}
