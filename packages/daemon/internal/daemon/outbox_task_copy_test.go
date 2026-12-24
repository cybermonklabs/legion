package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var copyIssue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
	Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A"}

type copyRig struct {
	pool    *store.Pool
	records *record.Postgres
	runtime *fake.Runtime
	runner  *outbox
	removed []workspace.Workspace
}

func newCopyRig(t *testing.T, issue record.Issue, tasks ...string) *copyRig {
	t.Helper()
	ctx := context.Background()
	rig := &copyRig{pool: isolatedOutboxPool(t), records: record.NewStore()}
	putOutboxIssue(t, rig.pool, rig.records, issue)
	if len(tasks) > 0 {
		v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
		var rows []record.PlanTask
		var steps []record.PlanStep
		for _, task := range tasks {
			rows = append(rows, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: task, PlanVersion: 1, BlockText: "Task " + task + ".", State: record.TaskWaiting})
			steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task, Position: 1, Role: "implementer",
				Type: stepplan.TypeImplementation})
		}
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := rig.records.PutPlan(ctx, tx, v, rows, steps); err != nil {
				return err
			}
			for _, task := range tasks {
				if _, err := rig.records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, task)); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("store the plan of %s: %v", issue.Key, err)
		}
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	rig.runtime = rt
	rig.runner = &outbox{log: quietLogger(), pool: rig.pool, dispatchProject: "LEGION", records: rig.records, supervisor: sup,
		trees: outboxTreeStore(t, rig.pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: claim.IssueBranch(issue.Key)}, nil
			},
			remove: func(_ context.Context, got workspace.Workspace, _ sync.Locker) error {
				rig.removed = append(rig.removed, got)
				return nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	return rig
}

func (rig *copyRig) issueCopy(t *testing.T) workspace.Workspace {
	t.Helper()
	working, err := workspace.Location(rig.runner.stateDir, ghrepo.MustParse(copyIssue.Repo), copyIssue.Key)
	if err != nil {
		t.Fatal(err)
	}
	return working
}

func (rig *copyRig) taskCopy(t *testing.T, branch string) workspace.Workspace {
	t.Helper()
	working, err := workspace.TaskLocation(rig.issueCopy(t), branch)
	if err != nil {
		t.Fatal(err)
	}
	return working
}

func (rig *copyRig) enqueue(t *testing.T, issue string, payload record.OutboxPayload) record.OutboxRow {
	t.Helper()
	row := mustOutboxRow(t, issue, payload, time.Now())
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		row.ID, err = rig.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("queue the %s row of %s: %v", row.Kind, issue, err)
	}
	return row
}

func TestTheRemovalOfARemovedTasksWorkingCopyRemovesThatCopyAlone(t *testing.T) {
	t.Parallel()
	rig := newCopyRig(t, copyIssue, "a", "c")
	row := rig.enqueue(t, copyIssue.Key, record.TaskCopyRemove{Task: "b", Branch: "legion/LEGION-208.b"})
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("remove the working copy of b: %v", err)
	}
	if want := []workspace.Workspace{rig.taskCopy(t, "legion/LEGION-208.b")}; !reflect.DeepEqual(rig.removed, want) {
		t.Fatalf("the working copies removed = %+v, want b's alone, %+v", rig.removed, want)
	}
	if got := rig.removed[0]; got.Clone != rig.issueCopy(t).Clone || filepath.Base(got.Dir) != "legion-208.b" {
		t.Fatalf("the removal of b's working copy was handed %+v, want the directory legion-208.b of the issue's clone", got)
	}
}

func TestTheRemovalOfAWorkingCopyFinishesWithoutActingWhereALiveTaskHoldsItOrAPodHoldsIt(t *testing.T) {
	t.Parallel()
	later := copyIssue
	later.Generation = 2
	rig := newCopyRig(t, later, "a", "b")
	row := rig.enqueue(t, later.Key, record.TaskCopyRemove{Task: "b", Branch: "legion/LEGION-208.b"})
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the late removal of b's working copy = %v, want it finished without acting", err)
	}
	if len(rig.removed) != 0 {
		t.Fatalf("the late removal of b's working copy removed %+v, want nothing: task b of generation 2 holds legion/LEGION-208.b", rig.removed)
	}

	pods := newCopyRig(t, copyIssue, "a")
	pods.runtime.InPod = true
	removal := pods.enqueue(t, copyIssue.Key, record.TaskCopyRemove{Task: "b", Branch: "legion/LEGION-208.b"})
	if err := pods.runner.execute(context.Background(), removal); err != nil {
		t.Fatalf("the removal of b's working copy under a runtime of pods = %v, want it finished without acting", err)
	}
	if len(pods.removed) != 0 {
		t.Fatalf("the removal of b's working copy under a runtime of pods removed %+v, want nothing", pods.removed)
	}
}

func TestTheRemovalOfAWorkingCopyWaitsForTheStopOfItsStepAndForAnyDeliveryOnItsBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newCopyRig(t, copyIssue, "a")
	stop := record.SuperviseRequest{Op: "step_stop", Tree: copyIssue.Tree, Role: claim.RoleImplementer, Generation: 1, Reason: "task b was stopped"}
	older := rig.enqueue(t, copyIssue.Key, stop)
	rig.enqueue(t, "LEGION-209", stop)
	rig.enqueue(t, copyIssue.Key, record.SuperviseRequest{Op: "end_session", Tree: copyIssue.Tree, Role: claim.RoleTester, Generation: 1})
	row := rig.enqueue(t, copyIssue.Key, record.TaskCopyRemove{Task: "b", Branch: "legion/LEGION-208.b"})
	rig.enqueue(t, copyIssue.Key, stop)
	if err := rig.runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) || len(rig.removed) != 0 {
		t.Fatalf("the removal with an older step_stop of the issue queued = %v (removed %+v), want a wait and nothing removed", err, rig.removed)
	}
	if _, err := rig.pool.Exec(ctx, `delete from outbox where id = $1`, older.ID); err != nil {
		t.Fatalf("finish the older step_stop: %v", err)
	}

	start := mustOutboxRow(t, copyIssue.Key, record.SuperviseRequest{Op: "start", Tree: copyIssue.Tree, Role: claim.RoleImplementer,
		Task: "Review b.", Generation: 1, Branch: "legion/LEGION-208.b"}, time.Now())
	start.ID = 1
	if err := rig.runner.execute(ctx, start); err != nil {
		t.Fatalf("start the implementer on b's branch: %v", err)
	}
	token, err := claim.NewToken("legion", copyIssue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	machine, found := rig.runner.supervisor.Machine(token)
	if !found || machine.Claim().Pending == nil || machine.Claim().Pending.Branch != "legion/LEGION-208.b" {
		t.Fatalf("premise: the implementer's claim holds a pending delivery on legion/LEGION-208.b, found %t", found)
	}
	if err := rig.runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) || len(rig.removed) != 0 {
		t.Fatalf("the removal with a delivery pending on b's branch = %v (removed %+v), want a wait and nothing removed", err, rig.removed)
	}

	if err := rig.runner.execute(ctx, mustOutboxRow(t, copyIssue.Key, record.SuperviseRequest{Op: "end_session", Tree: copyIssue.Tree,
		Role: claim.RoleImplementer, Generation: 1, Reason: "the implementer's session ends"}, time.Now())); err != nil {
		t.Fatalf("end the implementer's session: %v", err)
	}
	if held := machine.Claim(); held.State != supervise.StateQueued || held.Pending == nil || held.Pending.Branch != "legion/LEGION-208.b" {
		t.Fatalf("premise: the implementer's claim is queued with its delivery on legion/LEGION-208.b kept, claim %+v", held)
	}
	st, err := store.Open(ctx, rig.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	if _, err := st.PutClaim(ctx, machine.Claim()); err != nil {
		t.Fatalf("record the implementer's claim: %v", err)
	}
	if err := rig.runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) || len(rig.removed) != 0 {
		t.Fatalf("the removal with a delivery pending on b's branch of a queued claim that is not over = %v (removed %+v), want a wait and nothing removed",
			err, rig.removed)
	}

	until := time.Now().Add(-time.Minute)
	closing := copyIssue
	closing.Phase, closing.Status, closing.LingerUntil = phase.Done, "done", &until
	putOutboxIssue(t, rig.pool, rig.records, closing)
	if err := rig.runner.execute(ctx, mustOutboxRow(t, copyIssue.Key, record.SuperviseRequest{Op: "tree_close", Tree: copyIssue.Tree,
		Role: claim.RoleImplementer, Generation: 1, Linger: 1}, time.Now())); err != nil {
		t.Fatalf("close the implementer's claim: %v", err)
	}
	if held := machine.Claim(); held.State != supervise.StateQueued {
		t.Fatalf("premise: the implementer's claim is queued, its session ended by its tree's close, claim %+v", held)
	}
	var over bool
	if err := rig.pool.QueryRow(ctx, `select over from claims where token = $1`, string(token)).Scan(&over); err != nil || !over {
		t.Fatalf("premise: the store marks the implementer's claim over once its tree closed: over %t, %v", over, err)
	}
	if err := rig.runner.execute(ctx, row); err != nil {
		t.Fatalf("the removal once the claim is over: %v", err)
	}
	if want := []workspace.Workspace{rig.taskCopy(t, "legion/LEGION-208.b")}; !reflect.DeepEqual(rig.removed, want) {
		t.Fatalf("the working copies removed = %+v, want b's, %+v", rig.removed, want)
	}
}

func TestTheRemovalOfAWorkingCopyWaitsOnNoDecisionOfAnotherIssuesClaim(t *testing.T) {
	t.Parallel()
	rig := newCopyRig(t, copyIssue, "a")
	sup := rig.runner.supervisor
	rt := newStallingRuntime(t, rig.runtime, false)
	sup.deps.Runtime = rt
	other := architectClaim(t, sup, "LEGION-209", supervise.StateQueued)
	machine, _ := sup.Machine(other)
	rt.stalling.Store(true)
	go func() {
		_ = machine.Handle(context.Background(), supervise.RequestSpawn{Claim: other, From: supervise.AutomaticLaunch()})
	}()
	if held := testwait.Receive(t, "LEGION-209's architect's launch in the runtime", rt.entered); held != other {
		t.Fatalf("the launch held in the runtime is %s's, want LEGION-209's architect %s", held, other)
	}

	row := rig.enqueue(t, copyIssue.Key, record.TaskCopyRemove{Task: "b", Branch: "legion/LEGION-208.b"})
	if err := startLeftWithin(t, "the removal of b's working copy while LEGION-209's launch waits in the runtime", func() error {
		return rig.runner.execute(context.Background(), row)
	}); err != nil {
		t.Fatalf("the removal of b's working copy while LEGION-209's launch waits = %v, want it removed", err)
	}
	if want := []workspace.Workspace{rig.taskCopy(t, "legion/LEGION-208.b")}; !reflect.DeepEqual(rig.removed, want) {
		t.Fatalf("the working copies removed = %+v, want b's, %+v", rig.removed, want)
	}
}

func TestTheRemovalOfAnIssuesWorkspaceRemovesEachTasksWorkingCopy(t *testing.T) {
	t.Parallel()
	until := time.Now().Add(-time.Minute)
	done := copyIssue
	done.Phase, done.Status, done.Generation, done.LingerUntil = phase.Done, "done", 2, &until
	rig := newCopyRig(t, done)
	issueDir := rig.issueCopy(t).Dir
	beside := filepath.Dir(issueDir)
	for _, dir := range []string{"legion-208", "legion-208.b", "legion-208.c.2", "legion-208.c.2.removing", "legion-208.d.removing",
		"legion-2080", "legion-2080.b", "legion-208.join", "legion-208.lock", "legion-208.removing"} {
		if err := os.MkdirAll(filepath.Join(beside, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(beside, "legion-208.e"), []byte("no working copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(beside, "legion-208.f")); err != nil {
		t.Fatal(err)
	}

	if err := rig.runner.execute(context.Background(), mustOutboxRow(t, done.Key, record.WorkspaceRemove{Linger: done.Generation, Tree: done.Tree}, time.Now())); err != nil {
		t.Fatalf("remove the workspace of %s: %v", done.Key, err)
	}
	var got []string
	for _, removed := range rig.removed {
		got = append(got, filepath.Base(removed.Dir))
	}
	if want := []string{"legion-208.b", "legion-208.c.2", "legion-208.d", "legion-208"}; !slices.Equal(got, want) {
		t.Fatalf("the working copies the removal of %s's workspace removed = %v, want %v", done.Key, got, want)
	}
	for _, removed := range rig.removed[:3] {
		if removed.Clone != rig.issueCopy(t).Clone || !removed.TaskCopy {
			t.Fatalf("the working copy %s was removed as %+v, want a task's working copy of the issue's clone", removed.Dir, removed)
		}
	}

	alone := newCopyRig(t, done)
	if err := alone.runner.execute(context.Background(), mustOutboxRow(t, done.Key, record.WorkspaceRemove{Linger: done.Generation, Tree: done.Tree}, time.Now())); err != nil {
		t.Fatalf("remove the workspace of %s with no working copy of a task: %v", done.Key, err)
	}
	if want := []workspace.Workspace{alone.issueCopy(t)}; !reflect.DeepEqual(alone.removed, want) {
		t.Fatalf("the working copies removed with no working copy of a task = %+v, want the issue's own alone, %+v", alone.removed, want)
	}
}
