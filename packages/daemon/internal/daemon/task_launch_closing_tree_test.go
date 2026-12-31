package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const closingTreeAgent, closingTreeMovedTo = "same-worker", "LEGION-210"

// A child's ready task worker whose session the launch replaces starts again in the tree the child moved
// to. The child moved before the launch, and the cleanup of the tree it left has begun. The worker is
// still ready in that tree, and the next task asks for another model, so the launch ends the worker's
// session and starts a new process. A process started in the tree the child left gets a Sandbox there,
// and the cleanup of that tree deletes the Sandbox with the work in it.
func TestAReplacedTaskWorkerOfAMovedChildStartsInTheTreeItsIssueMovedTo(t *testing.T) {
	t.Parallel()
	f := newClosingTreeLaunch(t)
	if _, err := f.st.Pool().Exec(f.ctx, `update issues set tree = $2, parent = $2 where key = $1`, custodyTestIssue, closingTreeMovedTo); err != nil {
		t.Fatal(err)
	}
	if err := beginTreeCleanupForTest(f.ctx, f.st, custodyTestIssue); err != nil {
		t.Fatal(err)
	}

	err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot)
	starts := movedTaskStarts(f.r.rt, f.earlier)
	stored := f.storedTree(t)
	if err != nil || len(f.r.rt.CallsOf("Stop")) != 1 || len(starts) != 1 || starts[0].Spec.Tree != closingTreeMovedTo ||
		f.m.Claim().Tree != closingTreeMovedTo || stored != closingTreeMovedTo {
		t.Errorf("the launch answered %v, stopped %d processes and started workers in trees %v; the claim is in tree %s, stored in tree %s; want <nil>, the ready worker's process alone, and one worker, the claim and its row in tree %s",
			err, len(f.r.rt.CallsOf("Stop")), movedTaskTrees(starts), f.m.Claim().Tree, stored, closingTreeMovedTo)
	}
}

// A task start in a tree whose cleanup has begun starts nothing. The child moves, and the cleanup of the
// tree it left begins, while Dispatch confirms the start of the new process that replaces the session of
// the child's ready worker: after the launch read the child's tree for the start. The last check before the
// start refuses the tree, and a later pass of the launch starts the worker in the tree the child moved to.
func TestATaskStartInATreeWhoseCleanupHasBegunStartsNothing(t *testing.T) {
	t.Parallel()
	f := newClosingTreeLaunch(t)
	f.client.moveAt, f.client.moveTo, f.client.closes = 2, closingTreeMovedTo, custodyTestIssue

	err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot)
	starts := movedTaskStarts(f.r.rt, f.earlier)
	t.Logf("the first launch answered %v after %d confirmations; the claim is %s in tree %s", err, f.client.count(), f.m.Claim().State, f.m.Claim().Tree)
	if !errors.Is(err, errTaskLaunchHeld) || len(starts) != 0 {
		t.Fatalf("with the cleanup of tree %s begun at the start's confirmation the launch answered %v and started workers in trees %v, want the held start and no worker",
			custodyTestIssue, err, movedTaskTrees(starts))
	}
	for pass := 1; pass <= 4; pass++ {
		f.snapshot.Attempts[0].Launches = f.client.launches(closingTreeAgent, &f.place)
		err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot)
		starts := movedTaskStarts(f.r.rt, f.earlier)
		t.Logf("pass %d answered %v; workers started in trees %v; the claim is %s in tree %s", pass, err, movedTaskTrees(starts), f.m.Claim().State, f.m.Claim().Tree)
		if len(starts) == 0 {
			continue
		}
		if trees := movedTaskTrees(starts); err != nil || len(trees) != 1 || trees[0] != closingTreeMovedTo || f.m.Claim().Locator == nil ||
			f.m.Claim().Tree != closingTreeMovedTo || f.storedTree(t) != closingTreeMovedTo {
			t.Errorf("after the refused start pass %d answered %v, started workers in trees %v, left the claim in tree %s with process %v, and stored the claim in tree %s; want no error, one worker in tree %s, and the claim running there",
				pass, err, trees, f.m.Claim().Tree, f.m.Claim().Locator, f.storedTree(t), closingTreeMovedTo)
		}
		return
	}
	t.Errorf("four passes after the refused start started no worker for the task")
}

type closingTreeLaunch struct {
	ctx      context.Context
	r        *issueRig
	st       *store.Store
	worker   claim.Token
	m        *supervise.Machine
	w        *workflowRuntime
	client   *movedTaskClient
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
	place    report.Placement
	earlier  [2]int
}

func newClosingTreeLaunch(t *testing.T) *closingTreeLaunch {
	t.Helper()
	const oldModel, newModel, repo, task = "old-provider/old-model", "new-provider/new-model", "acme/widgets", "next"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{oldModel, newModel}}}
	r.sup.deps.SessionLost = func(supervise.Claim, supervise.SessionLoss, string) {}
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, r.project, closingTreeMovedTo, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(r.project, custodyTestIssue, closingTreeAgent)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, TreeEpoch: life.Epoch, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	r.conns.Register(worker, fake.NewConn())
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
	prior := dispatch.WorkflowTask{ID: "previous", Role: "implementer", Type: "implementation", Agent: closingTreeAgent, Model: oldModel, Repository: repo}
	if err := m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: prior, Placement: place}), supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(worker, m)
	if err := m.Handle(ctx, supervise.StreamAnswered{Claim: worker, Generation: m.Claim().Generation, Model: oldModel}); err != nil {
		t.Fatal(err)
	}
	previous := recordReadyTaskLaunch(t, st, m.Claim(), prior, &place)
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Root', 'implementing', 1, 'in_progress', 'AZ', 1)`, closingTreeMovedTo); err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	next := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: closingTreeAgent, Model: newModel, Repository: repo}}
	client := &movedTaskClient{st: st, team: take.TeamRun, revision: 6, sessions: map[uint64]string{}, retired: map[uint64]bool{}}
	ob := &outbox{supervisor: r.sup, pool: st.Pool(), records: record.NewStore(), log: quietLogger(), now: time.Now}
	return &closingTreeLaunch{ctx: ctx, r: r, st: st, worker: worker, m: m, client: client,
		w:        &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: ob},
		snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{next, previous}},
		slot:     dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true},
		place:    place, earlier: movedTaskMark(r.rt)}
}

func (f *closingTreeLaunch) storedTree(t *testing.T) string {
	t.Helper()
	var tree string
	if err := f.st.Pool().QueryRow(f.ctx, `select tree from claims where token = $1`, f.worker).Scan(&tree); err != nil {
		t.Fatal(err)
	}
	return tree
}

func beginTreeCleanupForTest(ctx context.Context, st *store.Store, tree string) error {
	_, err := st.Pool().Exec(ctx, `update tree_lifecycles set cleanup_started = true where tree = $1`, tree)
	return err
}
