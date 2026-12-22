package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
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
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
// at no act with one implementer step. Where more than one of tasks is needed by no other, the plan
// ends with z, waiting, which needs each of those: its one task that no task needs, as intake
// requires (record.HoldPlanSinks). The rig starts only tasks, never z.
func plannedRows(version int, tasks []plannedTask) ([]record.PlanTask, []record.PlanStep) {
	issue := taskBranchIssue
	var rows []record.PlanTask
	var steps []record.PlanStep
	shape := make([]stepplan.Task, len(tasks))
	for i, task := range tasks {
		shape[i] = stepplan.Task{ID: task.id, Needs: task.needs}
	}
	if sinks := stepplan.Sinks(shape); len(sinks) > 1 {
		tasks = append(slices.Clone(tasks), plannedTask{id: "z", needs: sinks})
	}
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
	rig.runner = &outbox{log: quietLogger(), pool: rig.pool, dispatchProject: "LEGION", records: rig.records, tokens: roleTokens{}, project: "legion", githubAPI: api, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	rig.runner.handlers = []intake.Handler{workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)}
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

// run executes a new task_branch row of task id at the issue's first generation once, as a lane
// does, as a later start of the task queues one, and fails the test where the executor answers an
// error. The row it finishes is gone, so the next run is a row of its own.
func (rig *taskBranchRig) run(t *testing.T, id string) {
	t.Helper()
	if err := rig.attempt(id); err != nil {
		t.Fatalf("execute the branch row of task %s: %v", id, err)
	}
}

// attempt queues a new task_branch row of task id at the issue's first generation, for the join
// the task's step waits for now, executes it once as a lane does, and answers what the executor
// answered.
func (rig *taskBranchRig) attempt(id string) error {
	row, err := rig.queue(id)
	if err != nil {
		return err
	}
	return rig.execute(row)
}

// queue writes a task_branch row of task id at the issue's first generation into the outbox, as
// the workflow queues one, and answers its id.
func (rig *taskBranchRig) queue(id string) (int64, error) {
	return rig.queueAt(taskBranchIssue.Generation, id)
}

// queueAt is queue at generation.
func (rig *taskBranchRig) queueAt(generation uint64, id string) (int64, error) {
	row, err := rig.rowOf(generation, id)
	if err != nil {
		return 0, err
	}
	var rowID int64
	err = store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		rowID, err = rig.records.EnqueueID(ctx, tx, row)
		return err
	})
	return rowID, err
}

// rowLease is the lease each claim the rig makes takes on its row.
const rowLease = time.Minute

// execute claims outbox row id now, as a lane does, executes it once and settles it as a lane
// does: a row the executor finished is removed, and any other gives its lease back, due again at
// once, keeping what it wrote on itself. It answers what the executor answered.
func (rig *taskBranchRig) execute(id int64) error {
	return rig.executeAt(id, time.Now())
}

// executeAt is execute by a lane whose clock reads now: a now past the lease of a run that never
// settled claims the row again.
func (rig *taskBranchRig) executeAt(id int64, now time.Time) error {
	row, ran, err := rig.runUnsettled(id, now)
	if err != nil {
		return err
	}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if ran == nil {
			return rig.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
		}
		return rig.records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, now, ran.Error(), nil)
	}); err != nil {
		return err
	}
	return ran
}

// runUnsettled claims outbox row id at now, as a lane does, and executes it once, settling
// nothing: the row keeps the claim's lease (rowLease), as a lane whose settle never committed
// leaves it, so only a claim once that lease lapsed runs it again. It answers the row as claimed
// and what the executor answered; err is a claim that failed.
func (rig *taskBranchRig) runUnsettled(id int64, now time.Time) (row record.OutboxRow, ran, err error) {
	ctx := context.Background()
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		claimed, ok, err := rig.records.ClaimRow(ctx, tx, id, now, rowLease)
		if err == nil && !ok {
			err = fmt.Errorf("outbox row %d could not be claimed", id)
		}
		row = claimed
		return err
	}); err != nil {
		return record.OutboxRow{}, nil, err
	}
	return row, rig.runner.execute(ctx, row), nil
}

// serve points the executor at a fake GitHub that hands each request to intercept first: intercept
// answers it and says so, or leaves it to the fake's repository. intercept runs on the fake's
// goroutine, outside every transaction of the executor, so a failure there is reported, not fatal.
func (rig *taskBranchRig) serve(t *testing.T, intercept func(w http.ResponseWriter, r *http.Request) bool) {
	t.Helper()
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if intercept(w, r) {
			return
		}
		if !rig.github.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
}

// requestFields is the string fields of r's JSON body, read and left for the handler that answers
// r. It runs on the fake's goroutine, so a failure is reported, not fatal.
func requestFields(t *testing.T, r *http.Request) map[string]string {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read the body of %s %s: %v", r.Method, r.URL.Path, err)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	fields := map[string]string{}
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Errorf("decode the body of %s %s: %v", r.Method, r.URL.Path, err)
	}
	return fields
}

// rowOf is the task_branch row that the start of task id at generation queued, for the attempt
// the task's row holds now (record.PlanTask.JoinAttempt), as the executor reads it without the
// outbox: a row that joins a need reads its head and keeps it on the outbox's row (queue).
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
// the change starts at its base's head now. Generation 1 gave task b a branch, which
// GitHub keeps at b's head of then, and main moved on with the merge. At generation 2, the issue's
// next change, b's start gives it a branch GitHub does not have, and its branch row makes that
// branch at main's head, leaving generation 1's branch of b where it stood.
//
// The fault it catches is the next change's b handed generation 1's branch again, which its row finds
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
	row, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's row: %v", err)
	}

	if _, ran, err := rig.runUnsettled(row, time.Now()); err != nil || ran != nil {
		t.Fatalf("the row's first run = %v (claim: %v), want it to succeed", ran, err)
	}
	if err := rig.executeAt(row, time.Now().Add(rowLease)); err != nil {
		t.Fatalf("the row's run again, once its unsettled first run's lease lapsed: %v", err)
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
	if id := fmt.Sprintf("task-joined:LEGION-208:1:d:%d", row); err != nil || !slices.Equal(ids, []string{id}) {
		t.Fatalf("the outbox's applied facts = %v, %v; want %s alone", ids, err, id)
	}

	rig.runner.handlers = []intake.Handler{&outboxFactHandler{err: errors.New("record unavailable")}}
	another, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's second row: %v", err)
	}
	if err := rig.execute(another); err == nil || !strings.Contains(err.Error(), "record unavailable") {
		t.Fatalf("the row whose fact failed answered %v, want the handler's failure", err)
	}
}

// A row that runs again, as an outbox row does when a lane's settle of a run that succeeded never
// commits, joins the heads its first run kept and finds each need joined already: GitHub answers
// each merge with 204, and no ref of the repository moves. The handler here leaves the task's wait
// standing, as a fact that failed does, so the row acts again.
func TestARowThatRunsAgainMovesNoRef(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
	rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	row, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's row: %v", err)
	}
	if _, ran, err := rig.runUnsettled(row, time.Now()); err != nil || ran != nil {
		t.Fatalf("the row's first run = %v (claim: %v), want it to succeed", ran, err)
	}
	before := rig.refs(t)

	if err := rig.executeAt(row, time.Now().Add(rowLease)); err != nil {
		t.Fatalf("the row's run again, once its unsettled first run's lease lapsed: %v", err)
	}

	if after := rig.refs(t); after != before {
		t.Fatalf("the refs after the row ran again:\n%s\nwant them as they were:\n%s", after, before)
	}
}

// GitHub's REST API takes no idempotency key, so a retry of a row whose first attempt ended at a
// write must not join work pushed to a need since: the retry joins the heads the row kept. The
// first attempt ends at one of two writes, and a commit is pushed to a need there. GitHub merges
// task c's head into d's join branch and the answer is lost, then c moves; or the create of the
// join branch fails before GitHub makes it, then a moves. The same row runs again, and d's branch
// stands at the join of a's and c's first heads: no pushed commit, and the join branch made at
// a's first head. The control: a new row, as a later start of the task queues, joins the moved
// need as it stands then.
func TestARetryJoinsTheHeadsItsRowKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// fails says whether a POST, with the string fields of its body, is the write the first
		// attempt ends at: d's join branch join, and task c's branch c and its first head cHead.
		fails func(r *http.Request, fields map[string]string, join, c, cHead string) bool
		// need is the task whose branch a commit is pushed to as the first attempt ends.
		need string
		// made says whether GitHub makes that write before its answer is lost.
		made bool
	}{
		{
			name: "the merge of c is made and its answer lost, then c moves",
			fails: func(r *http.Request, fields map[string]string, join, c, cHead string) bool {
				return r.URL.Path == "/repos/acme/widgets/merges" && fields["base"] == join && (fields["head"] == c || fields["head"] == cHead)
			},
			need: "c",
			made: true,
		},
		{
			name: "the create of the join branch fails, then a moves",
			fails: func(r *http.Request, fields map[string]string, join, c, cHead string) bool {
				return r.URL.Path == "/repos/acme/widgets/git/refs" && fields["ref"] == "refs/heads/"+join
			},
			need: "a",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, twoNeeds...)
			a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
			c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
			join := rig.branch(t, "d") + ".join"
			cBranch, needBranch := rig.branch(t, "c"), rig.branch(t, tc.need)
			var mu sync.Mutex
			var pushed string
			rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
				mu.Lock()
				defer mu.Unlock()
				if r.Method != http.MethodPost || pushed != "" || !tc.fails(r, requestFields(t, r), join, cBranch, c) {
					return false
				}
				if tc.made {
					// The caller's 502 leaves when this handler returns, so the need moves after
					// GitHub made the write and before the caller reads its lost answer.
					if made := githubtest.TookThenLost(w, r, rig.github.Handler); made != http.StatusCreated {
						t.Errorf("GitHub's write before the lost answer = %d, want 201", made)
					}
				} else {
					w.WriteHeader(http.StatusBadGateway)
				}
				var err error
				if pushed, err = rig.github.TryCommit(needBranch, map[string]string{tc.need + "2.txt": tc.need + "2\n"}, tc.need+"2"); err != nil {
					t.Errorf("push to %s as the first attempt ends: %v", tc.need, err)
				}
				return true
			})
			row, err := rig.queue("d")
			if err != nil {
				t.Fatalf("queue task d's row: %v", err)
			}
			if err := rig.execute(row); err == nil {
				t.Fatal("the attempt that ended at a write = nil, want its failure, retried")
			}
			mu.Lock()
			moved := pushed
			mu.Unlock()
			if moved == "" {
				t.Fatalf("the first attempt pushed nothing to %s, want it to end at the write the case names", tc.need)
			}

			if err := rig.execute(row); err != nil {
				t.Fatalf("the row's retry: %v", err)
			}

			joined := rig.github.Head(t, rig.branch(t, "d"))
			if parents := rig.parents(t, joined); !slices.Equal(parents, []string{a, c}) {
				t.Fatalf("task d's branch stands at %s with parents %v after the retry, want the join of task a's head %s and task c's head %s: the retry joined %s, pushed to %s after the first attempt",
					joined, parents, a, c, moved, tc.need)
			}

			rig.joinsAgain(t, "d")
			rig.run(t, "d")
			rejoined := rig.github.Head(t, join)
			if parents := rig.parents(t, rejoined); !slices.Equal(parents, []string{joined, moved}) {
				t.Fatalf("the join's head after a new row has parents %v, want the first join %s and %s's new head %s", parents, joined, tc.need, moved)
			}
			if head := rig.github.Head(t, rig.branch(t, "d")); !slices.Equal(rig.parents(t, head), []string{joined, rejoined}) {
				t.Fatalf("task d's branch after a new row has parents %v, want the first join %s and the new join %s", rig.parents(t, head), joined, rejoined)
			}
		})
	}
}

// A row that did not finish and runs again after a newer row of its task ran joins the needs as
// they stand, never at the heads it kept before the newer row was queued, so it writes over the
// newer row's conflicts only what a join of the needs as they stand finds. Task d needs a and c.
// Row R1 reads a's and c's heads and fails at its first merge. A commit that conflicts with a's
// work is pushed to c. R2, which a later start of d queues, records c's conflict. Then R1 runs
// again, and d still records it. R2 is queued once R1 kept its heads, or between R1's read of the
// heads and its keeping of them.
func TestAnOlderRowRunAfterANewerRowJoinsTheNeedsAsTheyStand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// inRead queues R2 while GitHub answers R1's read of c's head, before R1 keeps the heads.
		inRead bool
	}{
		{name: "R2 queued after R1 kept its heads"},
		{name: "R2 queued between R1's read of the heads and its keeping of them", inRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, twoNeeds...)
			rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"x.txt": "from a\n"}, "a")
			rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
			readC := "/repos/acme/widgets/git/ref/heads/" + rig.branch(t, "c")
			var mu sync.Mutex
			var queuedInRead int64
			failed := false
			rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
				mu.Lock()
				defer mu.Unlock()
				if tc.inRead && queuedInRead == 0 && r.Method == http.MethodGet && r.URL.Path == readC {
					var err error
					if queuedInRead, err = rig.queue("d"); err != nil {
						t.Errorf("queue R2 during R1's read of c's head: %v", err)
					}
				}
				if !failed && r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/merges" {
					failed = true
					w.WriteHeader(http.StatusBadGateway)
					return true
				}
				return false
			})
			older, err := rig.queue("d")
			if err != nil {
				t.Fatalf("queue R1: %v", err)
			}
			if err := rig.execute(older); err == nil {
				t.Fatal("R1's first run = nil, want the failure of its first merge, retried")
			}
			rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"x.txt": "from c\n"}, "c conflicts with a")
			mu.Lock()
			newer := queuedInRead
			mu.Unlock()
			if !tc.inRead {
				if newer, err = rig.queue("d"); err != nil {
					t.Fatalf("queue R2: %v", err)
				}
			} else if newer == 0 {
				t.Fatal("R2 was not queued during R1's read of c's head")
			}
			if err := rig.execute(newer); err != nil {
				t.Fatalf("R2's run: %v", err)
			}
			if conflicts := rig.task(t, "d").JoinConflicts; !slices.Equal(conflicts, []string{"c"}) {
				t.Fatalf("task d's join conflicts after R2 = %v, want [c]", conflicts)
			}

			if err := rig.execute(older); err != nil {
				t.Fatalf("R1's run again: %v", err)
			}

			if conflicts := rig.task(t, "d").JoinConflicts; !slices.Equal(conflicts, []string{"c"}) {
				t.Fatalf("task d's join conflicts after R1 ran again = %v, want [c]: R1 joined c at the head it read before R2 was queued", conflicts)
			}
		})
	}
}

// A head GitHub answers for a need's branch that is no full commit id fails the run before the row
// keeps it and before any write to GitHub. The outbox decodes a row's payload strictly, and refuses
// a kept head that is no full commit id, so a row that kept one could never run again, and no run
// could clear it. The fake answers c's head once in upper case; the row's next run, which reads it
// as GitHub writes it, joins the needs.
func TestAHeadThatIsNoCommitIDIsNeitherKeptNorSent(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	cBranch := rig.branch(t, "c")
	readC := "/repos/acme/widgets/git/ref/heads/" + cBranch
	var mu sync.Mutex
	upper := true
	var writes []string
	rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet {
			writes = append(writes, r.Method+" "+r.URL.Path)
			return false
		}
		if !upper || r.URL.Path != readC {
			return false
		}
		upper = false
		w.Header().Set("Content-Type", "application/json")
		if _, err := fmt.Fprintf(w, `{"ref":"refs/heads/%s","object":{"type":"commit","sha":%q}}`, cBranch, strings.ToUpper(c)); err != nil {
			t.Errorf("answer c's head in upper case: %v", err)
		}
		return true
	})
	row, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's row: %v", err)
	}

	err = rig.execute(row)

	if err == nil {
		t.Fatal("the run that read c's head in upper case = nil, want its failure")
	}
	mu.Lock()
	sent := slices.Clone(writes)
	mu.Unlock()
	if len(sent) != 0 {
		t.Errorf("the run that read c's head in upper case sent %v to GitHub, want nothing", sent)
	}
	var payload []byte
	if err := rig.pool.QueryRow(context.Background(), `select payload from outbox where id = $1`, row).Scan(&payload); err != nil {
		t.Fatalf("read task d's row: %v", err)
	}
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row, Kind: record.OutboxKindTaskBranch, Issue: taskBranchIssue.Key, Payload: payload})
	if err != nil || len(decoded.(record.TaskBranch).Heads) != 0 {
		t.Fatalf("task d's row after the refused head = %s (%v), want it to decode with no head kept", payload, err)
	}
	if err := rig.execute(row); err != nil {
		t.Fatalf("the row's next run: %v", err)
	}
	if head := rig.github.Head(t, rig.branch(t, "d")); !slices.Equal(rig.parents(t, head), []string{a, c}) {
		t.Fatalf("task d's branch after the row's next run has parents %v, want task a's head %s and task c's head %s", rig.parents(t, head), a, c)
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

// backlogStops are the three ways an issue stands stopped for Dispatch backlog, each as the columns
// of its row that stand it there: Dispatch shows it in backlog, an issue above it stands there, and
// the person's todo has come while its stop has not yet returned through admission. backlogReturn is
// its return through admission.
var backlogStops = []struct{ name, set string }{
	{"Dispatch shows the issue in backlog", `dispatch_status = 'backlog', ancestor_in_backlog = false, backlog_at = null`},
	{"an issue above it stands in backlog", `dispatch_status = 'in_progress', ancestor_in_backlog = true, backlog_at = null`},
	{"the person's todo has come, before the return through admission", `dispatch_status = 'todo', ancestor_in_backlog = false, backlog_at = now()`},
}

const backlogReturn = `dispatch_status = 'in_progress', ancestor_in_backlog = false, backlog_at = null, backlog_stopped = false`

// standIssue writes set, columns of backlogStops or backlogReturn, on the row of the issue key.
func standIssue(t *testing.T, pool *store.Pool, key, set string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update issues set `+set+` where key = $1`, key); err != nil {
		t.Fatalf("set %s on %s: %v", set, key, err)
	}
}

// A join row queued before Dispatch stops its issue reads and writes nothing on GitHub while the
// stop lasts (R36 of dispatch://INFRA-3570/spec): while Dispatch shows the issue in backlog, while
// an issue above it stands there, and after the person's todo while the issue's stop is still open,
// before its return through admission. Each run of the row then is a wait (wait.ErrWaiting), so the
// lane runs it again on its backoff, and the refs stay as they were. Once the issue is back, the
// same row makes b's branch at main's head, its one write, and finishes. The fault it catches is a
// join that runs while its issue is stopped (agents-b-red-revq-join-backlog-fence.patch), which
// makes b's branch during the backlog.
func TestAJoinQueuedBeforeABacklogWritesNothingUntilTheIssueReturns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
	var mu sync.Mutex
	var calls, writes []string
	rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method != http.MethodGet {
			writes = append(writes, r.Method+" "+r.URL.Path)
		}
		return false
	})
	seen := func() ([]string, []string) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls), slices.Clone(writes)
	}
	row, err := rig.queue("b")
	if err != nil {
		t.Fatalf("queue b's join row: %v", err)
	}
	before := rig.refs(t)
	main := rig.github.Head(t, "main")
	for _, stop := range backlogStops {
		standIssue(t, rig.pool, taskBranchIssue.Key, stop.set)
		if err := rig.execute(row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("where %s, b's join row answered %v, want a wait for the issue's return (wait.ErrWaiting)", stop.name, err)
		}
		if called, _ := seen(); len(called) != 0 {
			t.Fatalf("where %s, b's join row called GitHub %v, want no call", stop.name, called)
		}
		if after := rig.refs(t); after != before {
			t.Fatalf("where %s, the refs after b's join row are:\n%s\nwant them as they were:\n%s", stop.name, after, before)
		}
	}

	standIssue(t, rig.pool, taskBranchIssue.Key, backlogReturn)
	if err := rig.execute(row); err != nil {
		t.Fatalf("after the return, b's join row answered %v, want its join made", err)
	}
	if head := rig.github.Head(t, rig.branch(t, "b")); head != main {
		t.Fatalf("after the return, b's branch stands at %q, want main's head %s", head, main)
	}
	if _, wrote := seen(); len(wrote) != 1 {
		t.Fatalf("after the return, b's join row wrote %v to GitHub, want one write, b's branch", wrote)
	}
	var left int
	if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where id = $1`, row).Scan(&left); err != nil || left != 0 {
		t.Fatalf("after the return, b's join row is still in the outbox (%d rows, %v), want it finished", left, err)
	}
}
