package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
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
// at no act with one implementer step.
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

// firstStartKept is what a task's first start keeps on its row while its step waits for the join
// of its needs (record.Store.KeepWaitedStart): the start out of admitted, the task's first, which
// names no pull request of its own (workflow's startReady with firstStartPull).
var firstStartKept = record.WaitedStart{StepWaitFrom: phase.Admitted, StartFirst: true}

// newTaskBranchRig stores taskBranchIssue and its plan of tasks as the opening of the issue's gate
// leaves it (workflow's startReady, through recordtest.PutPlan), in a run of the release before,
// which takes no task attestations (newTaskBranchRigOfRun): each task that needs no other
// starts at its first step through the store's one write of a start (record.Store.StartTask),
// which gives it its branch — the first to start takes the issue's own branch, each later one
// legion/LEGION-208.<id> — and writes its step's wait for the join of its needs where the task
// works on a branch of its own, a wait the rig leaves open for the row to end. A task that needs
// another waits at no act until those needs finish, which begin does. The issue's own branch
// stands on the fake at the default branch, where the issue's branch row made it at admission.
//
// It also stands up the executor, which applies the end of each join through the real workflow
// engine, and the fake GitHub. Any request the fake does not serve fails the test. Every step gets
// its own agent through record.NameAgents, so none waits for a shared agent.
func newTaskBranchRig(t *testing.T, tasks ...plannedTask) *taskBranchRig {
	t.Helper()
	return newTaskBranchRigOfRun(t, false, tasks...)
}

// newAttestingTaskBranchRig is newTaskBranchRig in a run that takes task attestations, as each run
// this release starts does.
func newAttestingTaskBranchRig(t *testing.T, tasks ...plannedTask) *taskBranchRig {
	t.Helper()
	return newTaskBranchRigOfRun(t, true, tasks...)
}

// newTaskBranchRigOfRun is newTaskBranchRig in a run that takes task attestations where attestations
// says so. The run's row comes before the plan, as the run's first phase writes it before any task
// starts (record.Store.MarkRunStarted), and its rules stand from then on: a run this release starts
// takes the column's default, task attestations, and a run of the release before takes none and
// walks that release's line.
func newTaskBranchRigOfRun(t *testing.T, attestations bool, tasks ...plannedTask) *taskBranchRig {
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
	issueBranch := true
	for i := range rows {
		if len(rows[i].Needs) > 0 {
			continue
		}
		rows[i].State, rows[i].Place = record.TaskRunning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		if issueBranch {
			issueBranch = false
			continue
		}
		rows[i].StepWait, rows[i].WaitedStart = record.StepWaitJoin, firstStartKept
	}
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		// MarkRunStarted's last argument, the run's line, also chooses its rules: the line beside the
		// merge takes the column's default, and the line of the release before takes none.
		if err := rig.records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, v.GivenAt, attestations); err != nil {
			return err
		}
		return recordtest.PutPlan(ctx, tx, rig.records, v, rows, steps)
	}); err != nil {
		t.Fatalf("store the plan of %s: %v", issue.Key, err)
	}
	putOutboxIssue(t, rig.pool, rig.records, taskBranchIssue)
	fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "branch", claim.IssueBranch(issue.Key), "main")
	return rig
}

// begin starts task id at its first step, as the daemon starts a task whose needs have finished in
// a run that takes no task attestations: each need finishes first, done at the step it stands at,
// as the end of its last step leaves it in such a run (the tasks here hold one step each), and the
// start is the store's one write of a start (record.Store.StartTask), which gives the task its
// branch and leaves its step waiting for the join of its needs, with what that start kept
// (firstStartKept). A task that is already running, one the rig started, is left where it stands.
func (rig *taskBranchRig) begin(t *testing.T, id string) {
	t.Helper()
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.beginTask(ctx, tx, id)
	}); err != nil {
		t.Fatalf("start task %s of %s once its needs finished: %v", id, taskBranchIssue.Key, err)
	}
}

// start starts task id at its first step through the store's one write of a start, for a test
// whose own writes finished the task's needs, a pass under task attestations among them.
func (rig *taskBranchRig) start(t *testing.T, id string) {
	t.Helper()
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.startTask(ctx, tx, id)
	}); err != nil {
		t.Fatalf("start task %s of %s: %v", id, taskBranchIssue.Key, err)
	}
}

// beginTask finishes each need of task id, starting one that has not started itself, and starts id
// (begin), in tx.
func (rig *taskBranchRig) beginTask(ctx context.Context, tx pgx.Tx, id string) error {
	task, err := rig.storedTask(ctx, tx, id)
	if err != nil {
		return err
	}
	for _, need := range task.Needs {
		if err := rig.beginTask(ctx, tx, need); err != nil {
			return err
		}
		if err := rig.finishTask(ctx, tx, need); err != nil {
			return err
		}
	}
	return rig.startTask(ctx, tx, id)
}

// startTask starts task id at its first step in tx (recordtest.PutTasks), its step waiting for the
// join of its needs with what its start kept (firstStartKept), and leaves a task that is not
// waiting or stopped where it stands (begin). Each task the rig starts after its plan needs
// another, since the plan starts every task that needs none, so each such start joins.
func (rig *taskBranchRig) startTask(ctx context.Context, tx pgx.Tx, id string) error {
	task, err := rig.storedTask(ctx, tx, id)
	if err != nil {
		return err
	}
	if task.State != record.TaskWaiting && task.State != record.TaskStopped {
		return nil
	}
	return recordtest.PutTasks(ctx, tx, rig.records, time.Now().UTC(), []record.PlanTask{{Issue: taskBranchIssue.Key,
		Generation: taskBranchIssue.Generation, Task: id, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1},
		StepWait: record.StepWaitJoin, WaitedStart: firstStartKept}})
}

// finishTask moves task id done where it stands in tx, as the end of its last step does, and
// leaves a task that is done or left as it stands.
func (rig *taskBranchRig) finishTask(ctx context.Context, tx pgx.Tx, id string) error {
	task, err := rig.storedTask(ctx, tx, id)
	if err != nil || task.State == record.TaskDone || task.State == record.TaskLeft {
		return err
	}
	return rig.records.MoveTask(ctx, tx, task.ID, task.Place, record.TaskDone)
}

// startAgain is the store writes of the workflow's start again of stopped task id at its first
// step for reason, in tx (workflow's startAtFirstStep): the pass its stop ended is counted, and the
// task starts again (recordtest.PutTasks), which gives it its branch again and leaves its step
// waiting for a join of its own, one attempt after the last, keeping what that start would have
// told for after the join: its reason, the known absence of the task's pull request, and the move
// back out of held.
func (rig *taskBranchRig) startAgain(ctx context.Context, tx pgx.Tx, id, reason string) error {
	counts, err := rig.records.ReturnCounts(ctx, tx, taskBranchIssue.Key, taskBranchIssue.Generation, id)
	if err != nil {
		return err
	}
	counts.Pass++
	if err := rig.records.PutReturnCounts(ctx, tx, taskBranchIssue.Key, taskBranchIssue.Generation, id, counts); err != nil {
		return err
	}
	return recordtest.PutTasks(ctx, tx, rig.records, time.Now().UTC(), []record.PlanTask{{Issue: taskBranchIssue.Key,
		Generation: taskBranchIssue.Generation, Task: id, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1},
		StepWait: record.StepWaitJoin, WaitedStart: record.WaitedStart{StartReason: reason, StartPull: record.PullRequestSnapshot{Known: true},
			StepWaitFrom: phase.Held, StartMovedBack: true}}})
}

// storedTask is task id of the plan of taskBranchIssue at its generation, as its row holds it in
// tx.
func (rig *taskBranchRig) storedTask(ctx context.Context, tx pgx.Tx, id string) (record.PlanTask, error) {
	stored, err := rig.records.Plan(ctx, tx, taskBranchIssue.Key, taskBranchIssue.Generation)
	if err != nil {
		return record.PlanTask{}, err
	}
	task, ok := stored.TaskOf(id)
	if !ok {
		return record.PlanTask{}, fmt.Errorf("the plan of %s holds no task %s", taskBranchIssue.Key, id)
	}
	return task, nil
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
