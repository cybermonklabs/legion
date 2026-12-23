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

var taskBranchIssue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
	Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A"}

type taskBranchRig struct {
	pool    *store.Pool
	records *record.Postgres
	github  *githubtest.GitRepo
	runner  *outbox
	nextRow int64
}

type plannedTask struct {
	id       string
	needs    []string
	stepType stepplan.Type
}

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

var firstStartKept = record.WaitedStart{StepWaitFrom: phase.Admitted, StartFirst: true}

func newTaskBranchRig(t *testing.T, tasks ...plannedTask) *taskBranchRig {
	t.Helper()
	return newTaskBranchRigOfRun(t, false, tasks...)
}

func newAttestingTaskBranchRig(t *testing.T, tasks ...plannedTask) *taskBranchRig {
	t.Helper()
	return newTaskBranchRigOfRun(t, true, tasks...)
}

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

func (rig *taskBranchRig) begin(t *testing.T, id string) {
	t.Helper()
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.beginTask(ctx, tx, id)
	}); err != nil {
		t.Fatalf("start task %s of %s once its needs finished: %v", id, taskBranchIssue.Key, err)
	}
}

func (rig *taskBranchRig) start(t *testing.T, id string) {
	t.Helper()
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.startTask(ctx, tx, id)
	}); err != nil {
		t.Fatalf("start task %s of %s: %v", id, taskBranchIssue.Key, err)
	}
}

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

func (rig *taskBranchRig) finishTask(ctx context.Context, tx pgx.Tx, id string) error {
	task, err := rig.storedTask(ctx, tx, id)
	if err != nil || task.State == record.TaskDone || task.State == record.TaskLeft {
		return err
	}
	return rig.records.MoveTask(ctx, tx, task.ID, task.Place, record.TaskDone)
}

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

func (rig *taskBranchRig) task(t *testing.T, id string) record.PlanTask {
	t.Helper()
	return rig.taskAt(t, taskBranchIssue.Generation, id)
}

func (rig *taskBranchRig) branch(t *testing.T, id string) string {
	t.Helper()
	return rig.task(t, id).BranchOf(taskBranchIssue.Key)
}

func (rig *taskBranchRig) run(t *testing.T, id string) {
	t.Helper()
	if err := rig.attempt(id); err != nil {
		t.Fatalf("execute the branch row of task %s: %v", id, err)
	}
}

func (rig *taskBranchRig) attempt(id string) error {
	row, err := rig.queue(id)
	if err != nil {
		return err
	}
	return rig.execute(row)
}

func (rig *taskBranchRig) queue(id string) (int64, error) {
	return rig.queueAt(taskBranchIssue.Generation, id)
}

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

const rowLease = time.Minute

func (rig *taskBranchRig) execute(id int64) error {
	return rig.executeAt(id, time.Now())
}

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

func (rig *taskBranchRig) joinsAgain(t *testing.T, id string) {
	t.Helper()
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := rig.records.WaitForJoin(ctx, tx, taskBranchIssue.Key, taskBranchIssue.Generation, id, time.Now())
		return err
	}); err != nil {
		t.Fatalf("start task %s again: %v", id, err)
	}
}

func (rig *taskBranchRig) parents(t *testing.T, commit string) []string {
	t.Helper()
	line := fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "rev-list", "--parents", "-n", "1", commit)
	return strings.Fields(line)[1:]
}

func (rig *taskBranchRig) refs(t *testing.T) string {
	t.Helper()
	return fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "for-each-ref", "--format=%(refname) %(objectname)")
}
