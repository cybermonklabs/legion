package record

import (
	"context"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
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

// Restoring the held-bare refusal stops default's assignment in both legacy cases.
func TestDefaultTakesItsOwnBranchBesideALegacyTask(t *testing.T) {
	t.Parallel()
	for _, legacy := range []struct{ name, branch string }{
		{name: "assigned", branch: "legion/LEGION-208"},
		{name: "implicit"},
	} {
		t.Run(legacy.name, func(t *testing.T) {
			st := migratedStore(t)
			inTx(t, st, func(tx pgx.Tx) {
				putTasks(t, tx, planIssue, 1, 1, "legacy", "default")
				_, err := tx.Exec(t.Context(), `update plan_tasks set branch = $2, state = 'running', running_kind = 'step', position = 1
					where issue = $1 and task = 'legacy'`, planIssue, legacy.branch)
				must(t, err)
				if got := assign(t, tx, planIssue, 1, "default"); got != "legion/LEGION-208.default" {
					t.Errorf("default took %q, want legion/LEGION-208.default", got)
				}
				if got := assign(t, tx, planIssue, 1, "legacy"); got != "legion/LEGION-208" {
					t.Errorf("legacy task took %q, want legion/LEGION-208", got)
				}
			})
		})
	}
}

func TestTaskBranchPredictionDefersToStoredBranches(t *testing.T) {
	const issue = planIssue
	plan := StoredPlan{Tasks: []PlanTask{
		{Task: "legacy", Branch: "legion/LEGION-208", State: TaskRunning},
		{Task: "numbered", Branch: "legion/LEGION-208.numbered.2", State: TaskRunning},
		{Task: "default", State: TaskWaiting},
		{Task: "waiting", State: TaskWaiting},
	}}
	for id, want := range map[string]string{
		"legacy":   "legion/LEGION-208",
		"numbered": "legion/LEGION-208.numbered.2",
		"default":  "legion/LEGION-208.default",
		"waiting":  "legion/LEGION-208.waiting",
	} {
		task, ok := plan.TaskOf(id)
		if !ok {
			t.Fatalf("the plan does not hold %s", id)
		}
		if got := plan.PredictedTaskBranch(issue, task, nil); got != want {
			t.Errorf("predicted branch for %s = %q, want %q", id, got, want)
		}
	}

	for branch, want := range map[string]string{
		"legion/LEGION-208":            "legacy",
		"legion/LEGION-208.default":    "",
		"legion/LEGION-208.numbered.2": "numbered",
		"legion/LEGION-208.waiting":    "",
		"legion/LEGION-208.numbered":   "",
		"legion/LEGION-208.join":       "",
	} {
		if got, ok := plan.AssignedTaskOfBranch(issue, branch); got != want || ok != (want != "") {
			t.Errorf("AssignedTaskOfBranch(%q) = (%q, %v), want (%q, %v)", branch, got, ok, want, want != "")
		}
	}
}

// A merge-history read on the issue's bare ref would mistake the input task's merge for default's.
func TestMergeHistoryUsesTheMergingDefaultsAssignedBranch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		issue := issueFixture(planIssue)
		issue.Generation = 1
		seedAt(t, tx, issue, phase.Admitted)
		v := PlanVersion{Issue: planIssue, Generation: 1, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		const bare = "legion/LEGION-208"
		putPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: 1, Task: "legacy", PlanVersion: 1, State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
			{Issue: planIssue, Generation: 1, Task: "default", PlanVersion: 1, Needs: []string{"legacy"}, State: TaskWaiting},
		}, nil)
		_, err := tx.Exec(ctx, `update plan_tasks set branch = $2 where issue = $1 and generation = 1 and task = 'legacy'`, planIssue, bare)
		must(t, err)
		pull := func(branch string, number int) {
			must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: planIssue, Repo: issue.Repo, Number: number, Branch: branch,
				Base: issue.DefaultBranch, HeadSHA: strings.Repeat("a", 40), MergeSHA: strings.Repeat("b", 40), State: PullRequestMerged}))
		}
		pull(bare, 20)
		before, err := records.MergeHistoryOf(ctx, tx, planIssue)
		must(t, err)
		if before.Evidence.PullRequest != nil {
			t.Fatalf("merge history before default starts reads %+v, want no pull request owned by default", before)
		}
		if got := assign(t, tx, planIssue, 1, "default"); got != bare+".default" {
			t.Fatalf("default took %q, want %s.default", got, bare)
		}
		pull(bare+".default", 21)
		after, err := records.MergeHistoryOf(ctx, tx, planIssue)
		must(t, err)
		if after.Class != MergeHistoryAnswered || after.Evidence.PullRequest == nil || after.Evidence.PullRequest.Number != 21 {
			t.Errorf("merge history after default starts = %+v, want its own merge in #21", after)
		}
	})
}

// An earlier ref read cannot authorize a reset of the different ref selected at first start.
func TestAReaddedDefaultVerifiesTheRefItsFirstStartChooses(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	inTx(t, st, func(tx pgx.Tx) {
		const bare = "legion/LEGION-208"
		putTasks(t, tx, planIssue, 1, 1, "legacy", "default")
		_, err := tx.Exec(ctx, `update plan_tasks set branch = $2 where issue = $1 and generation = 1 and task = 'legacy'`, planIssue, bare)
		must(t, err)
		must(t, KeepReaddedRefs(ctx, tx, planIssue, 1, "default", map[string]ReaddedRef{
			bare + ".default": {Head: strings.Repeat("a", 40), Start: strings.Repeat("a", 40)},
		}))
		removeTask(t, tx, planIssue, 1, "legacy")
		putTasks(t, tx, planIssue, 1, 2, "default")
		if got := assign(t, tx, planIssue, 1, "default"); got != bare {
			t.Fatalf("default took %q after the incumbent left, want %s", got, bare)
		}
		var unread bool
		err = tx.QueryRow(ctx, `select coalesce((readded_refs -> $2::text ->> 'unread')::boolean, false)
			from plan_tasks where issue = $1 and generation = 1 and task = 'default'`, planIssue, bare).Scan(&unread)
		must(t, err)
		if !unread || taskOf(t, tx, planIssue, 1, "default").BranchAllocation == 0 {
			t.Fatalf("default's new ref %s needs the reused-ref check and has unread = %v", bare, unread)
		}
		refs, err := ReaddedTaskRefs(ctx, tx, planIssue, 1, "default")
		must(t, err)
		if _, ok := refs[bare+".default"]; ok {
			t.Fatalf("the ref check still names the abandoned choice: %v", refs)
		}
	})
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
	got := testwait.Receive(t, "task b's start to return", second)
	if got.err != nil || got.branch != "legion/LEGION-208.b" {
		t.Fatalf("task b's start = %q, %v; want legion/LEGION-208.b", got.branch, got.err)
	}
}
