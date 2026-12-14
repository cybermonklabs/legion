package daemon

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// taskBranchIssue is the issue whose plan each test of a task's branch stores.
var taskBranchIssue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
	Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A"}

// taskBranchRig is the executor of task_branch rows against a fake GitHub whose refs and commits are
// a real repository's, with the plan of taskBranchIssue stored.
type taskBranchRig struct {
	pool    *store.Pool
	records *record.Postgres
	github  *githubtest.GitRepo
	runner  *outbox
	// nextRow numbers the rows rowOf makes, so the facts two rows apply carry two ids.
	nextRow int64
}

// plannedTask is a task of the stored plan: its id and the ids it needs. Each has one implementer
// step.
type plannedTask struct {
	id       string
	needs    []string
	stepType stepplan.Type
}

// plannedRows is the rows of version of the plan of taskBranchIssue that gives tasks, each waiting
// at no act with one implementer step.
func plannedRows(version int, tasks []plannedTask) ([]record.PlanTask, []record.PlanStep) {
	issue := taskBranchIssue
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range tasks {
		role, kind := "implementer", task.stepType
		if kind == "" {
			kind = stepplan.TypeImplementation
		} else if kind == stepplan.TypeReview {
			role = "reviewer"
		}
		rows = append(rows, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: task.id, PlanVersion: version, BlockText: "Task " + task.id + ".",
			Needs: task.needs, State: record.TaskWaiting})
		steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: 1, Role: role, Type: kind})
	}
	return rows, steps
}

// newTaskBranchRig stores taskBranchIssue and its plan of tasks, starts each task in the order of
// their ids as the start of tasks does (its branch given, record.Store.AssignTaskBranch, then the
// task moved to running at its first step, whose step waits for its join, record.Store.WaitForJoin,
// attempt 1), and stands up the executor, which applies the end of each join through the real
// workflow engine, and the fake GitHub. Any request the fake does not serve fails the test. Each
// rig is the store as the start of tasks leaves it with a plan of several tasks that register_plan
// took. Every step gets its own agent through record.NameAgents, so none waits for a shared agent.
func newTaskBranchRig(t *testing.T, tasks ...plannedTask) *taskBranchRig {
	t.Helper()
	ctx := context.Background()
	rig := &taskBranchRig{pool: isolatedOutboxPool(t), records: record.NewStore(), github: githubtest.GitRepository(t, "acme", "widgets", "main")}
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !rig.github.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	rig.runner = &outbox{log: quietLogger(), pool: rig.pool, dispatchProject: "LEGION", records: rig.records, tokens: roleTokens{}, project: "legion", githubAPI: api}
	rig.runner.handlers = []intake.Handler{workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())}
	issue := taskBranchIssue
	v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	rows, steps := plannedRows(1, tasks)
	steps = record.NameAgents(nil, nil, nil, steps)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.PutPlan(ctx, tx, v, rows, steps); err != nil {
			return err
		}
		for _, task := range tasks {
			if _, err := rig.records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, task.id)); err != nil {
				return err
			}
			if err := rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, task.id), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
			if _, err := rig.records.WaitForJoin(ctx, tx, issue.Key, issue.Generation, task.id, time.Now()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("store the plan of %s: %v", issue.Key, err)
	}
	putOutboxIssue(t, rig.pool, rig.records, taskBranchIssue)
	return rig
}

// taskAt is task id of the plan at generation, as its row holds it.
func (rig *taskBranchRig) taskAt(t *testing.T, generation uint64, id string) record.PlanTask {
	t.Helper()
	var stored *record.StoredPlan
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = rig.records.Plan(ctx, tx, taskBranchIssue.Key, generation)
		return err
	}); err != nil {
		t.Fatalf("read the plan of %s at generation %d: %v", taskBranchIssue.Key, generation, err)
	}
	task, ok := stored.TaskOf(id)
	if !ok {
		t.Fatalf("the plan of %s at generation %d holds no task %s", taskBranchIssue.Key, generation, id)
	}
	return task
}

// task is the stored row of task id, at the issue's first generation.
func (rig *taskBranchRig) task(t *testing.T, id string) record.PlanTask {
	t.Helper()
	return rig.taskAt(t, taskBranchIssue.Generation, id)
}

// branch is the branch of task id, as its row holds it.
func (rig *taskBranchRig) branch(t *testing.T, id string) string {
	t.Helper()
	return rig.task(t, id).BranchOf(taskBranchIssue.Key)
}

// run executes the task_branch row of task id, at the issue's first generation, and fails the
// test where the executor answers an error.
func (rig *taskBranchRig) run(t *testing.T, id string) {
	t.Helper()
	if err := rig.attempt(id); err != nil {
		t.Fatalf("execute the branch row of task %s: %v", id, err)
	}
}

// attempt executes the task_branch row of task id at the issue's first generation once, as a lane
// does, and answers what the executor answered: the row of the join the task's step waits for now.
func (rig *taskBranchRig) attempt(id string) error {
	row, err := rig.rowOf(taskBranchIssue.Generation, id)
	if err != nil {
		return err
	}
	return rig.runner.execute(context.Background(), row)
}

// rowOf is the task_branch row that the start of task id at generation queued, for the attempt
// the task's row holds now (record.PlanTask.JoinAttempt).
func (rig *taskBranchRig) rowOf(generation uint64, id string) (record.OutboxRow, error) {
	var attempt int
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := rig.records.Plan(ctx, tx, taskBranchIssue.Key, generation)
		if err != nil {
			return err
		}
		task, ok := stored.TaskOf(id)
		if !ok {
			return errors.New("the plan holds no task " + id)
		}
		attempt = task.JoinAttempt
		return nil
	}); err != nil {
		return record.OutboxRow{}, err
	}
	row, err := record.NewOutboxRow(taskBranchIssue.Key, record.TaskBranch{Generation: generation, Task: id, Attempt: attempt}, time.Now())
	rig.nextRow++
	row.ID = rig.nextRow
	return row, err
}

// joinsAgain is a start again of task id at the issue's first generation: its step waits for a join
// of its own, one attempt after the last.
func (rig *taskBranchRig) joinsAgain(t *testing.T, id string) {
	t.Helper()
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := rig.records.WaitForJoin(ctx, tx, taskBranchIssue.Key, taskBranchIssue.Generation, id, time.Now())
		return err
	}); err != nil {
		t.Fatalf("start task %s again: %v", id, err)
	}
}

// parents is the parents of commit in the fake's repository, in order.
func (rig *taskBranchRig) parents(t *testing.T, commit string) []string {
	t.Helper()
	line := fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "rev-list", "--parents", "-n", "1", commit)
	return strings.Fields(line)[1:]
}

// refs is every ref of the fake's repository and the commit it names, one line each.
func (rig *taskBranchRig) refs(t *testing.T) string {
	t.Helper()
	return fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "for-each-ref", "--format=%(refname) %(objectname)")
}

// A task that needs no task starts at the issue's default branch, whether it holds the issue's own
// branch or one of its own, and joins nothing.
func TestATaskWithNoNeedsStartsAtTheDefaultBranch(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
	main := rig.github.Head(t, "main")
	for _, id := range []string{"a", "b"} {
		rig.run(t, id)
		branch := rig.branch(t, id)
		if head := rig.github.Head(t, branch); head != main {
			t.Errorf("task %s's branch %s stands at %q, want main's head %s", id, branch, head, main)
		}
		if conflicts := rig.task(t, id).JoinConflicts; len(conflicts) != 0 {
			t.Errorf("task %s's join conflicts = %v, want none", id, conflicts)
		}
	}
	if got, want := rig.branch(t, "b"), "legion/LEGION-208.b"; got != want {
		t.Fatalf("task b's branch = %s, want %s", got, want)
	}
}

// A next change starts its tasks on the work its issue's earlier generation merged, so a task of
// the change starts at its base's head now. Generation 1 gave task b legion/LEGION-208.b, which
// GitHub keeps at b's head of then, and main moved on with the merge. At generation 2, the issue's
// next change, b's start gives it a branch GitHub does not have, and its branch row makes that
// branch at main's head, leaving legion/LEGION-208.b where it stood.
//
// The fault it catches is the next change's b handed legion/LEGION-208.b again, which its row finds
// on GitHub and leaves at generation 1's head (its control: TestATaskWithNoNeedsStartsAtTheDefaultBranch,
// where a generation that gave the name no task before makes the branch at main's head).
func TestANextChangesTaskStartsAtItsBasesHeadNow(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
	rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
	old := rig.github.Commit(t, rig.branch(t, "b"), map[string]string{"b.txt": "b\n"}, "b at generation 1")
	main := rig.github.Commit(t, "main", map[string]string{"b.txt": "b\n"}, "the merge of generation 1")
	next := taskBranchIssue
	next.Generation, next.NextChange = 2, 2
	rows, steps := plannedRows(1, []plannedTask{{id: "a"}, {id: "b"}})
	for i := range rows {
		rows[i].Generation = next.Generation
	}
	for i := range steps {
		steps[i].Generation = next.Generation
	}
	v := record.PlanVersion{Issue: next.Key, Generation: next.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, rig.records, next); err != nil {
			return err
		}
		if err := rig.records.PutPlan(ctx, tx, v, rows, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			task := storedTaskID(t, tx, rig.records, next.Key, next.Generation, id)
			if _, err := rig.records.AssignTaskBranch(ctx, tx, task); err != nil {
				return err
			}
			if err := rig.records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
		}
		_, err := rig.records.WaitForJoin(ctx, tx, next.Key, next.Generation, "b", time.Now())
		return err
	}); err != nil {
		t.Fatalf("start the next change of %s: %v", next.Key, err)
	}
	row, err := rig.rowOf(next.Generation, "b")
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute the branch row of task b of the next change: %v", err)
	}
	branch := rig.taskAt(t, next.Generation, "b").BranchOf(next.Key)
	if head := rig.github.Head(t, branch); head != main {
		t.Fatalf("task b of the next change was given %s, which stands at %q, want main's head %s (generation 1 left b at %s)", branch, head, main, old)
	}
	if head := rig.github.Head(t, "legion/LEGION-208.b"); head != old {
		t.Fatalf("legion/LEGION-208.b stands at %q after the next change's row, want generation 1's head %s left as it stood", head, old)
	}
}

// A task that needs one task starts at the head of that task's branch.
func TestATaskWithOneNeedStartsAtItsHead(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "d", needs: []string{"a"}})
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")

	rig.run(t, "d")

	if head := rig.github.Head(t, rig.branch(t, "d")); head != a {
		t.Fatalf("task d's branch stands at %q, want task a's head %s", head, a)
	}
}

// twoNeeds is a plan whose task d needs tasks a and c, in that order.
var twoNeeds = []plannedTask{{id: "a"}, {id: "c"}, {id: "d", needs: []string{"a", "c"}}}

// A task that needs two tasks starts from their join: its branch starts at the first need's head,
// in the order of its needs, and the second need is merged into it, so the branch's head is a merge
// commit whose parents are the two needs' heads, in that order.
func TestATaskWithTwoNeedsStartsAtTheirMerge(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")

	rig.run(t, "d")

	head := rig.github.Head(t, rig.branch(t, "d"))
	if parents := rig.parents(t, head); !slices.Equal(parents, []string{a, c}) {
		t.Fatalf("the parents of task d's head %s = %v, want task a's head %s and task c's head %s", head, parents, a, c)
	}
	if conflicts := rig.task(t, "d").JoinConflicts; len(conflicts) != 0 {
		t.Fatalf("task d's join conflicts = %v, want none", conflicts)
	}
}

// A need whose changes conflict with the needs joined before it is no refusal: GitHub's 409 is
// recorded as a join conflict of that need, and the branch stands on the needs that joined.
func TestAJoinThatConflictsIsRecordedAndTheBranchStandsOnTheFirstNeed(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"x.txt": "from a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"x.txt": "from c\n"}, "c")

	rig.run(t, "d")

	if head := rig.github.Head(t, rig.branch(t, "d")); head != a {
		t.Fatalf("task d's branch stands at %q, want task a's head %s", head, a)
	}
	if conflicts := rig.task(t, "d").JoinConflicts; !slices.Equal(conflicts, []string{"c"}) {
		t.Fatalf("task d's join conflicts = %v, want [c]", conflicts)
	}
}

// The end of a join is a fact: once its merges end, the row applies intake.TaskJoined through the
// runner's handlers, naming the task, the branch and the needs it joined, each need GitHub refused
// as a conflict and whether the join branch merged into the task's branch, under an id of the
// issue, the generation, the task and the row, so a row that runs again applies one fact. The
// handler's failure is the row's, which retries.
func TestTheEndOfAJoinIsAppliedAsAFact(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	handler := &outboxFactHandler{}
	rig.runner.handlers = []intake.Handler{handler}
	rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"x.txt": "from a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"x.txt": "from c\n"}, "c")
	row, err := rig.rowOf(taskBranchIssue.Generation, "d")
	if err != nil {
		t.Fatal(err)
	}
	row.ID = 17

	for range 2 {
		if err := rig.runner.execute(context.Background(), row); err != nil {
			t.Fatalf("execute the branch row of task d: %v", err)
		}
	}

	want := intake.TaskJoined{Issue: taskBranchIssue.Key, Generation: taskBranchIssue.Generation, Task: "d", Branch: "legion/LEGION-208.d",
		Needs: []string{"a", "c"}, Conflicts: []string{"c"}, Attempt: 1}
	got := handler.facts()
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("the facts the row applied = %#v, want the one %#v", got, want)
	}
	var ids []string
	rows, err := rig.pool.Query(context.Background(), `select event_id from processed_events where source = 'outbox' order by event_id`)
	if err == nil {
		ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil || !slices.Equal(ids, []string{"task-joined:LEGION-208:1:d:17"}) {
		t.Fatalf("the outbox's applied facts = %v, %v; want task-joined:LEGION-208:1:d:17 alone", ids, err)
	}

	rig.runner.handlers = []intake.Handler{&outboxFactHandler{err: errors.New("record unavailable")}}
	row.ID = 18
	if err := rig.runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "record unavailable") {
		t.Fatalf("the row whose fact failed answered %v, want the handler's failure", err)
	}
}

// A row that runs again, as an outbox row can where the end of its join failed, finds each need
// joined already: GitHub answers each merge with 204, and no ref of the repository moves. The
// handler here leaves the task's wait standing, as a fact that failed does, so the row acts again.
func TestARowThatRunsAgainMovesNoRef(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
	rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	rig.run(t, "d")
	before := rig.refs(t)

	rig.run(t, "d")

	if after := rig.refs(t); after != before {
		t.Fatalf("the refs after the row ran again:\n%s\nwant them as they were:\n%s", after, before)
	}
}

// A row of a task whose branch GitHub has, where an earlier start left it before a later version
// gave the task another need, joins both needs on the separate join branch, then merges that
// branch into the task's branch, keeping the task's earlier head as the first parent.
func TestAStartAgainJoinsANeedItLacks(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+rig.branch(t, "d"), a)

	rig.run(t, "d")

	// A multi-need join now puts the needs' heads on .join, not directly on d.
	join := rig.github.Head(t, rig.branch(t, "d")+".join")
	if join == "" {
		t.Fatal("GitHub has no join branch for task d")
	}
	if parents := rig.parents(t, join); !slices.Equal(parents, []string{a, c}) {
		t.Fatalf("the parents of the join head %s = %v, want task a's head %s and task c's head %s", join, parents, a, c)
	}
	head := rig.github.Head(t, rig.branch(t, "d"))
	if parents := rig.parents(t, head); !slices.Equal(parents, []string{a, join}) {
		t.Fatalf("the parents of task d's head %s = %v, want its earlier head %s and its join branch's head %s", head, parents, a, join)
	}
	if conflicts := rig.task(t, "d").JoinConflicts; len(conflicts) != 0 {
		t.Fatalf("task d's join conflicts = %v, want none", conflicts)
	}
}

// A row of a task the plan no longer holds, of an issue of a tree that lingers, or of a generation
// the issue has left finishes without acting: it makes no branch and moves no ref. Each case has
// its own rig, and every real task's row names its current join attempt, so neither another case's
// lingering root nor an obsolete attempt can mask the fence under test. The unfenced control
// creates b's branch at main with that same current-attempt row.
func TestATaskBranchRowThatServesNoStartingTaskFinishesWithoutActing(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"removed task", "lingering tree", "stale generation", "current unfenced row"} {
		t.Run(name, func(t *testing.T) {
			rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
			row, err := rig.rowOf(taskBranchIssue.Generation, "b")
			if err != nil {
				t.Fatal(err)
			}
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := payload.(record.TaskBranch).Attempt, rig.task(t, "b").JoinAttempt; got == 0 || got != want {
				t.Fatalf("b's row names attempt %d, want its current attempt %d", got, want)
			}
			switch name {
			case "removed task":
				row = mustOutboxRow(t, taskBranchIssue.Key, record.TaskBranch{Generation: taskBranchIssue.Generation, Task: "gone"}, time.Now())
			case "lingering tree":
				until := time.Now().Add(time.Hour)
				putOutboxIssue(t, rig.pool, rig.records, record.Issue{Key: "LEGION-210", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
					Tree: "LEGION-210", Title: "Closed", Phase: phase.Done, Generation: 1, Status: "backlog", Rank: "V", LingerUntil: &until})
				child, root := taskBranchIssue, "LEGION-210"
				child.Tree, child.Parent = root, &root
				putOutboxIssue(t, rig.pool, rig.records, child)
			case "stale generation":
				left := taskBranchIssue
				left.Generation++
				putOutboxIssue(t, rig.pool, rig.records, left)
			}
			before := rig.refs(t)
			main := rig.github.Head(t, "main")
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("execute the %s's branch row: %v", name, err)
			}
			after := rig.refs(t)
			if name == "current unfenced row" {
				if head := rig.github.Head(t, rig.branch(t, "b")); head != main {
					t.Fatalf("b's unfenced branch stands at %s, want main's head %s", head, main)
				}
				if after == before {
					t.Fatal("the current unfenced row created no branch")
				}
			} else if after != before {
				t.Fatalf("the refs after the %s's row:\n%s\nwant them as they were:\n%s", name, after, before)
			}
		})
	}
}
