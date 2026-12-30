package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const placedTreeRoot = "LEGION-208"

// A child's own task launches its worker in the tree its issue is placed in, its root's, not in a tree
// named after the child. A claim in another tree than its issue's is one the outbox's next start for the
// issue ends as carried from that tree (outbox.stopElsewhere), and the task launch then starts it again:
// the worker would start, end and start.
func TestAChildsTaskLaunchesItsWorkerInTheTreeItsIssueIsPlacedIn(t *testing.T) {
	t.Parallel()
	f := newPlacedTreeLaunch(t, true)
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	if trees := f.spawnTrees(); len(trees) != 1 {
		t.Fatalf("runtime launches in trees %v, want one worker for the child's task", trees)
	}
	if token, tree := f.claimTree(); tree != placedTreeRoot {
		t.Fatalf("the task claim %s of %s is in tree %s, want its issue's tree %s: the next start for %s would end it as carried from tree %s",
			token, custodyTestIssue, tree, placedTreeRoot, custodyTestIssue, tree)
	}
}

// A daemon before this one saved a child's task claim in a tree named after the child, and left it queued
// with its launch reserved. The launch moves that saved claim to the tree the child's issue is placed in
// before it starts it, so the runtime gets the issue's tree and no start for the child ends the worker as
// carried from another tree.
func TestAChildsTaskMovesItsSavedClaimToTheTreeItsIssueIsPlacedInBeforeItStarts(t *testing.T) {
	t.Parallel()
	f := newPlacedTreeLaunch(t, true)
	worker, err := claim.NewToken(f.r.project, custodyTestIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.ReserveTaskLaunch(f.ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1},
		f.take.TeamRun, worker); err != nil {
		t.Fatalf("reserve the saved claim's launch: %v", err)
	}
	if err := f.st.AdmitTaskClaim(f.ctx, supervise.Claim{Token: worker, Project: f.r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued}); err != nil {
		t.Fatalf("save the claim in the tree named after %s: %v", custodyTestIssue, err)
	}
	err = f.launch()
	trees := f.spawnTrees()
	token, saved := f.claimTree()
	if err != nil || !slices.Equal(trees, []string{placedTreeRoot}) || token != string(worker) || saved != placedTreeRoot {
		t.Fatalf("the launch over the claim %s saved in tree %s returned %v, started workers in trees %v and left claim %s in tree %s, "+
			"want one worker started in its issue's tree %s and the saved claim moved there",
			worker, custodyTestIssue, err, trees, token, saved, placedTreeRoot)
	}
}

// Until the tree the child's issue is placed in is recorded, the launch of its own task starts nothing: it
// reserves no launch and makes no claim, which it would otherwise make in a tree named after the child.
// Once the tree is recorded, the next launch starts the worker there.
func TestAChildsTaskStartsNothingUntilTheTreeItsIssueIsPlacedInIsRecorded(t *testing.T) {
	t.Parallel()
	f := newPlacedTreeLaunch(t, false)
	err := f.launch()
	trees, claims, launches := f.spawnTrees(), f.count(`select count(*) from claims where issue = $1`), f.count(`select count(*) from task_agent_launches where issue = $1`)
	if err != nil || len(trees) != 0 || claims != 0 || launches != 0 {
		t.Fatalf("with no recorded tree for %s the launch returned %v, started workers in trees %v and left %d claims and %d launches, "+
			"want nothing started, claimed or reserved", custodyTestIssue, err, trees, claims, launches)
	}
	f.place(placedTreeRoot)
	err = f.launch()
	trees = f.spawnTrees()
	if _, tree := f.claimTree(); err != nil || !slices.Equal(trees, []string{placedTreeRoot}) || tree != placedTreeRoot {
		t.Fatalf("once %s is recorded in tree %s the launch returned %v, started workers in trees %v and claimed in tree %s, want one worker started there",
			custodyTestIssue, placedTreeRoot, err, trees, tree)
	}
}

// The child's issue moves to another root while its task launch waits for Dispatch's last confirmation,
// after the launch read the tree and admitted its claim there. The bind of the process checks the issue's
// current tree, so no worker starts in the tree the issue left; the next launch moves the claim to the
// issue's new tree and starts the worker there.
func TestAChildsTaskStartsNoWorkerInTheTreeItsIssueLeftBeforeTheBind(t *testing.T) {
	t.Parallel()
	const moved = "LEGION-210"
	f := newPlacedTreeLaunch(t, true)
	f.root(moved)
	f.client.moveAt, f.client.moveTo = 2, moved
	err := f.launch()
	trees := f.spawnTrees()
	if f.client.confirmations != 2 || !errors.Is(err, store.ErrTaskCustodyChanged) || len(trees) != 0 {
		t.Fatalf("with %s moved to tree %s at the last of %d confirmations the launch returned %v and started workers in trees %v, "+
			"want the bind refused and no worker started in the tree it left, %s", custodyTestIssue, moved, f.client.confirmations, err, trees, placedTreeRoot)
	}
	err = f.launch()
	trees = f.spawnTrees()
	if _, tree := f.claimTree(); err != nil || !slices.Equal(trees, []string{moved}) || tree != moved {
		t.Fatalf("the launch after the move returned %v, started workers in trees %v and left the claim in tree %s, want one worker started in %s",
			err, trees, tree, moved)
	}
}

type placedTreeLaunch struct {
	t        *testing.T
	ctx      context.Context
	st       *store.Store
	r        *issueRig
	w        *workflowRuntime
	client   *placedTreeClient
	take     store.SavedTaskTake
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
}

func newPlacedTreeLaunch(t *testing.T, placed bool) *placedTreeLaunch {
	t.Helper()
	f := &placedTreeLaunch{t: t, ctx: t.Context(), st: openOutboxStore(t, isolatedOutboxPool(t))}
	f.root(placedTreeRoot)
	if placed {
		f.place(placedTreeRoot)
	}
	f.r = newIssueRig(t)
	f.r.sup.store, f.r.sup.deps.Store = f.st, f.st
	f.r.sup.deps.Specs = custodyPlacementSpecs{}
	var err error
	if f.take, err = f.st.ReserveTaskTake(f.ctx, custodyTestIssue, "build", 5); err != nil {
		t.Fatal(err)
	}
	if err := f.st.RecordTaskTake(f.ctx, f.take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	f.client = &placedTreeClient{custodyPlacementClient: custodyPlacementClient{taskConfirmationTestClient{team: f.take.TeamRun, acceptedRevision: 6}}, st: f.st}
	f.w = &workflowRuntime{pool: f.st.Pool(), bootStore: f.st, dispatch: f.client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: f.r.sup}}
	f.snapshot = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: f.take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"}, Current: true}}}
	f.slot = dispatch.WorkflowTaskSlot{Key: "build", TeamRun: f.take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	return f
}

func (f *placedTreeLaunch) root(key string) {
	f.t.Helper()
	if _, err := f.st.Pool().Exec(f.ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Root', 'implementing', 1, 'in_progress', 'A' || $1, 1)`, key); err != nil {
		f.t.Fatalf("record the root %s: %v", key, err)
	}
}

func (f *placedTreeLaunch) place(root string) {
	f.t.Helper()
	if _, err := f.st.Pool().Exec(f.ctx, `insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $2, $2, 'LEGION', 'Build the fixture', 'implementing', 1, 'in_progress', 'B', 1)`, custodyTestIssue, root); err != nil {
		f.t.Fatalf("record %s in the tree of %s: %v", custodyTestIssue, root, err)
	}
}

func (f *placedTreeLaunch) launch() error {
	return f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot)
}

func (f *placedTreeLaunch) spawnTrees() []string {
	var trees []string
	for _, call := range f.r.rt.CallsOf("Spawn") {
		trees = append(trees, call.Spec.Tree)
	}
	return trees
}

func (f *placedTreeLaunch) claimTree() (token, tree string) {
	f.t.Helper()
	if err := f.st.Pool().QueryRow(f.ctx, `select token, tree from claims where issue = $1`, custodyTestIssue).Scan(&token, &tree); err != nil {
		f.t.Fatalf("read the task claim of %s: %v", custodyTestIssue, err)
	}
	return token, tree
}

func (f *placedTreeLaunch) count(query string) int {
	f.t.Helper()
	var n int
	if err := f.st.Pool().QueryRow(f.ctx, query, custodyTestIssue).Scan(&n); err != nil {
		f.t.Fatalf("count %q for %s: %v", query, custodyTestIssue, err)
	}
	return n
}

type placedTreeClient struct {
	custodyPlacementClient
	st     *store.Store
	moveAt int
	moveTo string
}

func (c *placedTreeClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := c.custodyPlacementClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil && c.moveTo != "" && c.confirmations == c.moveAt {
		_, err = c.st.Pool().Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, issue, c.moveTo)
	}
	return confirmed, err
}
