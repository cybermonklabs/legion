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

// copyIssue is the issue whose working copies each test of this file removes.
var copyIssue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
	Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A"}

// copyRig is the executor of the removals of copyIssue's working copies on the daemon's host,
// whose removal records each working copy it is handed (removed) and removes nothing.
type copyRig struct {
	pool    *store.Pool
	records *record.Postgres
	runtime *fake.Runtime
	runner  *outbox
	removed []workspace.Workspace
}

// newCopyRig stores issue and its plan at the issue's generation, one task for each of tasks in
// that order, each given its branch as its start gives it (record.Store.AssignTaskBranch): the
// first takes the issue's own branch, each other legion/<KEY>.<id>.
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

// issueCopy is copyIssue's own working copy as Location names it on the rig's host.
func (rig *copyRig) issueCopy(t *testing.T) workspace.Workspace {
	t.Helper()
	working, err := workspace.Location(rig.runner.stateDir, ghrepo.MustParse(copyIssue.Repo), copyIssue.Key)
	if err != nil {
		t.Fatal(err)
	}
	return working
}

// taskCopy is the working copy of the task whose branch is branch, beside copyIssue's own on the
// rig's host (workspace.TaskLocation).
func (rig *copyRig) taskCopy(t *testing.T, branch string) workspace.Workspace {
	t.Helper()
	working, err := workspace.TaskLocation(rig.issueCopy(t), branch)
	if err != nil {
		t.Fatal(err)
	}
	return working
}

// enqueue writes payload as a row of issue and answers it with the id the outbox gave it.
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

// The removal of a removed task's working copy removes that working copy and no other: of the plan
// of a, which holds the issue's own branch, and c, on a branch of its own, the row that names
// the branch of b, a task a later version removed, removes the working copy
// <state>/workspaces/acme/widgets/legion-208.b, handed the issue's clone, and neither the issue's
// own working copy nor c's.
//
// The fault it catches is the working copy of a removed task left on the host, and a removal that
// takes another task's, or the issue's own (its control: the removal of the issue's Location in
// place of the task's, which removes legion-208).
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

// A removal finishes without acting where the branch it names is held by a task of the plan the
// issue runs now: a later generation gives the names of an earlier one again, so the working copy
// of b's branch is then a task's of that generation. The issue stands at generation 2,
// whose plan's task b holds that branch again; the row of generation 1's removal of b removes
// nothing, and so does one on a runtime that provisions each claim's workspace in its pod, whose
// disk the daemon does not reach.
//
// The fault it catches is a late removal that takes the working copy of a live task (its controls:
// the executor without the plan's read, and without the pods' fence; each removes legion-208.b).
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

// A removal of a removed task's working copy queued before Dispatch stops the issue removes nothing
// while the stop lasts (R36 of dispatch://INFRA-3570/spec), in each of backlogStops: each run is a
// wait (wait.ErrWaiting). Once the issue is back the same row removes b's working copy. The fault it
// catches is a removal that runs while its issue is stopped (agents-b-red-revq-copy-backlog.patch),
// which removes legion-208.b during the backlog.
func TestTheRemovalOfAWorkingCopyWaitsForTheIssuesReturnFromBacklog(t *testing.T) {
	t.Parallel()
	rig := newCopyRig(t, copyIssue, "a", "c")
	row := rig.enqueue(t, copyIssue.Key, record.TaskCopyRemove{Task: "b", Branch: "legion/LEGION-208.b"})
	for _, stop := range backlogStops {
		standIssue(t, rig.pool, copyIssue.Key, stop.set)
		if err := rig.runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("where %s, the removal of b's working copy answered %v, want a wait for the issue's return (wait.ErrWaiting)", stop.name, err)
		}
		if len(rig.removed) != 0 {
			t.Fatalf("where %s, the removal of b's working copy removed %+v, want nothing", stop.name, rig.removed)
		}
	}
	standIssue(t, rig.pool, copyIssue.Key, backlogReturn)
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("after the return, the removal of b's working copy answered %v, want it removed", err)
	}
	if want := []workspace.Workspace{rig.taskCopy(t, "legion/LEGION-208.b")}; !reflect.DeepEqual(rig.removed, want) {
		t.Fatalf("after the return, the working copies removed = %+v, want b's alone, %+v", rig.removed, want)
	}
}

// A removal waits while the claim still holds a pending delivery on the branch: its turn
// may work there, or its next start may deliver there. Once the claim is over, the copy goes.
func TestTheRemovalOfAWorkingCopyWaitsForAnyDeliveryOnItsBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newCopyRig(t, copyIssue, "a")
	rig.enqueue(t, copyIssue.Key, record.SuperviseRequest{Op: "end_session", Tree: copyIssue.Tree, Role: claim.RoleTester, Generation: 1})
	row := rig.enqueue(t, copyIssue.Key, record.TaskCopyRemove{Task: "b", Branch: "legion/LEGION-208.b"})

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

	// The implementer's session ends while its issue stays in the workflow: the claim is queued
	// with its delivery kept, as the store records it, and is not over, so it still holds the
	// removal back.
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

	// The tree closes at the expiry of its linger: the issue leaves the workflow for good, so the
	// store marks the queued claim over, and the close ends nothing more of it.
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

// A removal reads whole only the claims of its own issue, each told from the claim its machine last
// published: a launch of another issue's claim that waits in the runtime, as a Sandbox relaunch
// waits on a busy cluster, holding its machine through that call, holds no removal of the issue's
// working copies back. The other issue's architect's launch is held in the runtime until the test ends,
// and the removal of b's working copy finishes while it still waits, removing that copy.
//
// The fault it catches is a removal that reads every supervised claim whole (its control: the
// executor without the read of each machine's published issue before supervise.Machine.Claim,
// under which the removal waits on the other issue's launch and does not return within
// startLeftBound).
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

// The removal of an issue's workspace at its linger's expiry removes each task's working copy
// beside the issue's own, then the issue's own: legion-208.b, legion-208.c.2, whose aside a removal
// cut short left beside it, and legion-208.d, of which only that aside is left. It removes nothing
// of another issue (legion-2080, legion-2080.b), nothing that is no task's working copy
// (legion-208.join, legion-208.lock), not the aside of the issue's own (legion-208.removing, which
// the issue's own removal clears), and no file or link that bears a task's name (legion-208.e,
// legion-208.f). An issue with no working copy of a task removes its own alone.
//
// The fault it catches is the working copy of each task of an issue left on the host for ever once
// the issue's tree closes (its control: removeWorkspace without the task copies, which removes
// legion-208 alone).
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
