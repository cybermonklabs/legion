package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const closingTreeAgent, closingTreeSecond, closingTreeMovedTo = "same-worker", "second-worker", "LEGION-210"

const closingTreePull, closingTreeHead = 41, "afc27ea4919b09d87d4eded8c9fd40ff2636f666"

// A child's ready task worker whose process the next task would replace ends in the tree the child left
// before the launch reads anything else, and the next pass starts the task in the tree the child moved to.
// The launch replaces the process when the next task asks for another model (EndIncompatibleTaskSession)
// or reviews a pull request (StopReadyTaskProcess). The child moved before the launch. The cleanup of the
// tree it left has begun before the launch, and it ends between the worker's end and the start. A process
// started in the tree the child left gets a Sandbox there, and the cleanup of that tree deletes the Sandbox
// with the work in it.
func TestAReplacedTaskWorkerOfAMovedChildStartsInTheTreeItsIssueMovedTo(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]closingTreeSetup{
		"the next task asks for another model": {},
		"the next task reviews a pull request": {review: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			replacedWorkerStartsInTheTreeItsIssueMovedTo(t, setup)
		})
	}
}

func replacedWorkerStartsInTheTreeItsIssueMovedTo(t *testing.T, setup closingTreeSetup) {
	t.Helper()
	f := newClosingTreeLaunch(t, setup)
	if _, err := f.st.Pool().Exec(f.ctx, `update issues set tree = $2, parent = $2 where key = $1`, custodyTestIssue, closingTreeMovedTo); err != nil {
		t.Fatal(err)
	}
	if err := beginTreeCleanupForTest(f.ctx, f.st, custodyTestIssue); err != nil {
		t.Fatal(err)
	}

	stoppedFirst := -1
	starts, answers := f.launchUntilStarted(t, func(pass int) {
		if pass == 1 {
			stoppedFirst = closingTreeStops(f.r.rt, f.worker)
			if err := confirmTreeCleanupForTest(f.ctx, f.st, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
		}
	})
	stored := f.storedTree(t, f.worker)
	if len(answers) < 2 || stoppedFirst != 1 || closingTreeStops(f.r.rt, f.worker) != 1 || len(starts) != 1 ||
		starts[0].Spec.Tree != closingTreeMovedTo || f.m.Claim().Tree != closingTreeMovedTo || stored != closingTreeMovedTo {
		t.Errorf("the passes answered %v; the first stopped the ready worker %d times, and all stopped it %d times; workers started in trees %v; the claim is in tree %s, stored in tree %s; want a first pass that ends the worker and starts nothing, one stop, then one worker, the claim and its row in tree %s",
			answers, stoppedFirst, closingTreeStops(f.r.rt, f.worker), movedTaskTrees(starts), f.m.Claim().Tree, stored, closingTreeMovedTo)
	}
}

type closingTreeSetup struct {
	childOf   string
	sameModel bool
	review    bool
	second    supervise.ClaimState
	// nextRole, where set, is the role of the next task: the same agent key and model as the first, another role.
	nextRole string
}

type closingTreeLaunch struct {
	ctx          context.Context
	r            *issueRig
	st           *store.Store
	worker       claim.Token
	m            *supervise.Machine
	conn         *fake.Conn
	secondWorker claim.Token
	second       *supervise.Machine
	w            *workflowRuntime
	client       *movedTaskClient
	snapshot     dispatch.WorkflowSnapshot
	slot         dispatch.WorkflowTaskSlot
	place        report.Placement
	earlier      [2]int
}

func newClosingTreeLaunch(t *testing.T, setup closingTreeSetup) *closingTreeLaunch {
	t.Helper()
	const oldModel, newModel, repo, task = "old-provider/old-model", "new-provider/new-model", "acme/widgets", "next"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{oldModel, newModel}}}
	r.sup.deps.SessionLost = func(supervise.Claim, supervise.SessionLoss, string) {}
	own, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.OpenTreeLifecycle(ctx, r.project, closingTreeMovedTo, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Root', 'implementing', 1, 'in_progress', 'AZ', 1)`, closingTreeMovedTo); err != nil {
		t.Fatal(err)
	}
	tree, epoch := custodyTestIssue, own.Epoch
	if setup.childOf != "" {
		tree, epoch = setup.childOf, other.Epoch
		if _, err := st.Pool().Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, custodyTestIssue, setup.childOf); err != nil {
			t.Fatal(err)
		}
	}
	worker, err := claim.AgentToken(r.project, custodyTestIssue, closingTreeAgent)
	if err != nil {
		t.Fatal(err)
	}
	role, taskRole, taskType := claim.RoleImplementer, "implementer", "implementation"
	if setup.review {
		role, taskRole, taskType = claim.RoleReviewer, "reviewer", ""
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
		Tree: tree, TreeEpoch: epoch, Role: role, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(worker, conn)
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
	prior := dispatch.WorkflowTask{ID: "previous", Role: taskRole, Type: taskType, Agent: closingTreeAgent, Model: oldModel, Repository: repo}
	if err := m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: prior, Placement: place}), supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(worker, m)
	if err := m.Handle(ctx, supervise.StreamAnswered{Claim: worker, Generation: m.Claim().Generation, Model: oldModel}); err != nil {
		t.Fatal(err)
	}
	previous := recordReadyTaskLaunch(t, st, m.Claim(), prior, &place)
	f := &closingTreeLaunch{ctx: ctx, r: r, st: st, worker: worker, m: m, conn: conn, place: place}
	if setup.second != "" {
		f.secondWorker, f.second = newClosingTreeSecond(t, r, tree, epoch, setup.second, oldModel, place)
	}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	model := newModel
	if setup.sameModel || setup.review || setup.nextRole != "" {
		model = oldModel
	}
	nextRole, nextType := taskRole, taskType
	if setup.nextRole != "" {
		nextRole, nextType = setup.nextRole, ""
	}
	next := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: task, Role: nextRole, Type: nextType, Agent: closingTreeAgent, Model: model, Repository: repo}}
	var pulls []dispatch.WorkflowPull
	if setup.review {
		next.Definition.PullRequest = closingTreePull
		pulls = []dispatch.WorkflowPull{{Repository: repo, Number: closingTreePull, Head: closingTreeHead, State: "open"}}
	}
	f.client = &movedTaskClient{st: st, team: take.TeamRun, revision: 6, sessions: map[uint64]string{}, retired: map[uint64]bool{}}
	ob := &outbox{supervisor: r.sup, pool: st.Pool(), records: record.NewStore(), log: quietLogger(), now: time.Now}
	f.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: f.client, dispatchProject: "LEGION", projectID: r.project, outbox: ob}
	f.snapshot = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{next, previous},
		PullRequests: pulls}
	f.slot = dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
	f.earlier = movedTaskMark(r.rt)
	return f
}

func newClosingTreeSecond(t *testing.T, r *issueRig, tree string, epoch uint64, state supervise.ClaimState, model string, place report.Placement) (claim.Token, *supervise.Machine) {
	t.Helper()
	ctx := t.Context()
	token, err := claim.AgentToken(r.project, custodyTestIssue, closingTreeSecond)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: token, Project: r.project, Issue: custodyTestIssue,
		Tree: tree, TreeEpoch: epoch, Role: claim.RoleReviewer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	r.conns.Register(token, fake.NewConn())
	prior := dispatch.WorkflowTask{ID: "second", Role: "reviewer", Type: "review", Agent: closingTreeSecond, Model: model, Repository: place.Repository}
	if err := m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: prior, Placement: place}), supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(token, m)
	if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatal(err)
	}
	if state == supervise.StateIdle {
		if err := m.Handle(ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
			t.Fatal(err)
		}
	}
	if got := m.Claim().State; got != state {
		t.Fatalf("the second worker is %s, want %s", got, state)
	}
	return token, m
}

func (f *closingTreeLaunch) launchUntilStarted(t *testing.T, between func(pass int)) ([]fake.Call, []error) {
	t.Helper()
	var answers []error
	for pass := 1; pass <= 4; pass++ {
		f.snapshot.Attempts[0].Launches = f.client.launches(closingTreeAgent, &f.place)
		answers = append(answers, f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot))
		testwait.Returns(t, "the task worker to settle", f.m.Wait)
		if starts := movedTaskStarts(f.r.rt, f.earlier); len(starts) > 0 {
			return starts, answers
		}
		if between != nil {
			between(pass)
		}
	}
	return nil, answers
}

func (f *closingTreeLaunch) storedTree(t *testing.T, token claim.Token) string {
	t.Helper()
	var tree string
	if err := f.st.Pool().QueryRow(f.ctx, `select tree from claims where token = $1`, token).Scan(&tree); err != nil {
		t.Fatal(err)
	}
	return tree
}

func closingTreeStops(rt *fake.Runtime, token claim.Token) int {
	stops := 0
	for _, call := range rt.CallsOf("Stop") {
		if call.Locator.Claim == token {
			stops++
		}
	}
	return stops
}

func beginTreeCleanupForTest(ctx context.Context, st *store.Store, tree string) error {
	_, err := st.Pool().Exec(ctx, `update tree_lifecycles set cleanup_started = true where tree = $1`, tree)
	return err
}

func confirmTreeCleanupForTest(ctx context.Context, st *store.Store, tree string) error {
	_, err := st.Pool().Exec(ctx, `update tree_lifecycles set cleanup_started = true, cleanup_confirmed_at = now() where tree = $1`, tree)
	return err
}
