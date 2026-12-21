package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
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

// taskCopy is the shared working copy an earlier release made of the task whose branch is branch,
// beside copyIssue's own on the rig's host (workspace.TaskLocations): the rig supervises no claim
// of the issue, so it is the one copy a removal names.
func (rig *copyRig) taskCopy(t *testing.T, branch string) workspace.Workspace {
	t.Helper()
	copies, err := workspace.TaskLocations(rig.issueCopy(t), branch, nil)
	if err != nil {
		t.Fatal(err)
	}
	return copies[0]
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

// The removal of a removed task's working copies removes an agent session's copy only where no
// session of that agent may still work in it and it holds nothing origin does not hold. Three
// agents of the issue each made a copy of b's branch, and the daemon supervises a claim of each:
// the implementer's session is live (between its turns, holding its session lease, HoldSession),
// so its copy stays; the tester's copy holds an edit no push carried, which Remove would abandon,
// so it stays with that edit; the reviewer's is idle and clean, so it goes, and the clone no longer
// lists its jj workspace. The row finishes: a kept copy goes with its session's end
// (RemoveSessionCopies) or with the issue's removal. Every workspace is real, made against a local
// bare remote standing in for GitHub (localGitHubRunner), and the act runs the workspace package as
// a daemon with no pane user runs it (ownActs).
//
// The fault it catches is a removal that deletes a live session's files or abandons its unpushed
// commits (its controls: the act without the session lease, which removes the implementer's copy;
// and without the read of the copy's work, which removes the tester's).
func TestTheRemovalOfARemovedTasksCopiesKeepsOneASessionHoldsOrThatHoldsWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const branch = "legion/LEGION-208.b"
	home := t.TempDir()
	repo := ghrepo.MustParse(copyIssue.Repo)
	run := newLocalGitHubRunner(t, home, repo, "tracked.txt", "tracked\n")
	pushTaskBranch(t, home, run.remote, branch, "b.txt")
	rig := newCopyRig(t, copyIssue, "a")
	rig.runner.acts = outboxActs{
		provision: func(ctx context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Provision(ctx, run, request)
		},
		removeTaskCopy: func(ctx context.Context, got workspace.Workspace, store sync.Locker, log func(string)) (string, error) {
			return workspace.RemoveTaskCopy(ctx, run, got, store, log)
		},
	}
	if err := rig.runner.provisionIn(ctx, copyIssue.Key, repo, "main", false); err != nil {
		t.Fatalf("provision the issue's workspace: %v", err)
	}
	issue := rig.issueCopy(t)
	copies := map[claim.Agent]string{}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		made, err := workspace.ProvisionTask(ctx, ctx, run, issue.Dir, branch, claim.Agent(role), func(string) {})
		if err != nil {
			t.Fatalf("make the %s's copy of %s: %v", role, branch, err)
		}
		copies[claim.Agent(role)] = made.Dir
		if _, _, err := rig.runner.supervisor.Create(ctx, supervise.Claim{Token: mustClaimToken(t, copyIssue.Key, role), Project: "legion",
			Tree: copyIssue.Tree, Issue: copyIssue.Key, Role: role, State: supervise.StateQueued}, ""); err != nil {
			t.Fatalf("supervise the %s's claim: %v", role, err)
		}
	}
	release, err := workspace.HoldSession(ctx, issue.Dir, "implementer", func(string) {})
	if err != nil {
		t.Fatalf("hold the implementer's session lease: %v", err)
	}
	defer release()
	unpushed := filepath.Join(copies["tester"], "unpushed.txt")
	if err := os.WriteFile(unpushed, []byte("work no push carried\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	row := rig.enqueue(t, copyIssue.Key, record.TaskCopyRemove{Task: "b", Branch: branch})
	if err := rig.runner.execute(ctx, row); err != nil {
		t.Fatalf("the removal of b's working copies: %v", err)
	}
	if _, err := os.Stat(filepath.Join(copies["implementer"], ".jj")); err != nil {
		t.Errorf("the implementer's copy %s, which its live session holds the lease of, after the removal: %v, want it kept", copies["implementer"], err)
	}
	if body, err := os.ReadFile(unpushed); err != nil || string(body) != "work no push carried\n" {
		t.Errorf("the tester's copy holds unpushed.txt as %q, %v after the removal, want it kept with its edit", body, err)
	}
	if _, err := os.Lstat(copies["reviewer"]); !os.IsNotExist(err) {
		t.Errorf("the reviewer's idle clean copy %s after the removal: %v, want it removed", copies["reviewer"], err)
	}
	if listed := fixturegit.Isolated(t, home).Run(issue.Dir, "jj", "workspace", "list", "--ignore-working-copy", "-R", issue.Clone); strings.Contains(listed, filepath.Base(copies["reviewer"])+":") ||
		!strings.Contains(listed, filepath.Base(copies["implementer"])+":") || !strings.Contains(listed, filepath.Base(copies["tester"])+":") {
		t.Errorf("the clone lists the workspaces %q, want the implementer's and the tester's copies and not the reviewer's", listed)
	}
}

// pushTaskBranch pushes one commit adding file to branch on the bare remote, from a clone of its own
// made on the remote's default branch, with the fixture environment of home.
func pushTaskBranch(t *testing.T, home, remote, branch, file string) {
	t.Helper()
	fixture := fixturegit.Isolated(t, home)
	clone := filepath.Join(t.TempDir(), "other")
	fixture.Run(filepath.Dir(clone), "git", "clone", "--quiet", remote, clone)
	fixture.Run(clone, "git", "checkout", "--quiet", "-b", branch)
	if err := os.WriteFile(filepath.Join(clone, file), []byte(file+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fixture.Run(clone, "git", "add", file)
	fixture.Run(clone, "git", "commit", "--quiet", "-m", "add "+file)
	fixture.Run(clone, "git", "push", "--quiet", "origin", branch)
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

// A removal waits while the process that worked in the working copy may still run: while an older
// step_stop row of the issue, the stop of the removed task's step, is still queued; and while a
// claim of the issue that is not over (claims.over) holds a pending delivery on the branch, whose
// turn works in that copy and whose send would make it again. A queued claim whose issue is still
// in the workflow is not over: its next start delivers on that branch, so it holds the removal back
// too. A step_stop queued after the removal, one of another issue and an end_session of another
// role hold nothing back. Once the claim is over, its tree closed, the copy goes.
//
// The fault it catches is a working copy removed under the agent that works in it (its controls:
// the executor without the step_stop's read, and without the read of the claims' deliveries; each
// removes legion-208.b while the test expects a wait), and a removal that waits for ever on a
// claim the desired state can no longer start.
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
	if err := st.PutClaim(ctx, machine.Claim()); err != nil {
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
	// The removal takes the shared copy an earlier release made and the copy of b's branch of each
	// agent session whose claim the daemon supervises, the implementer's here.
	want, err := workspace.TaskLocations(rig.issueCopy(t), "legion/LEGION-208.b", []claim.Agent{"implementer"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rig.removed, want) {
		t.Fatalf("the working copies removed = %+v, want b's shared copy and the implementer's, %+v", rig.removed, want)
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
	go func() { _ = machine.Handle(context.Background(), supervise.RequestSpawn{Claim: other}) }()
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
