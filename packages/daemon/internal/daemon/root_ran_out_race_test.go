package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// reopenHook runs hook once when the outbox reopens a tree for a retro start, before the reopen: a step of the start
// between the outbox's first read of the claim and its last, which runs without the claim machine's lock.
type reopenHook struct {
	outboxTrees
	hook func()
}

func (h *reopenHook) ReopenTreeForRetro(ctx context.Context, project, tree string) (treelifecycle.Lifecycle, bool, error) {
	if hook := h.hook; hook != nil {
		h.hook = nil
		hook()
	}
	return h.outboxTrees.ReopenTreeForRetro(ctx, project, tree)
}

// A start reads the claim twice: once before the steps a launch needs first, and once when it launches. A root
// architect's claim can spend its failure budget between the two reads, since those steps run without the claim
// machine's lock. The owner's retro start here finds the claim failed with no budget spent, so it passes the first
// read; while it reopens the tree, a retry of the claim is refused at its only launch, and the claim fails with its
// launch failures run out. The start then launches nothing more, and the claim stays failed where the retry left it:
// a launch here would spend a new budget, and the next end would ask the root's assignee a second question.
func TestARetroStartOfARootArchitectWhoseClaimRunsOutDuringTheStartLaunchesNothing(t *testing.T) {
	t.Parallel()
	root := checkRoot()
	r := newRetroOutboxRig(t, []record.Issue{root})
	r.sup.deps.Limits.LaunchFailures = 1
	architect := mustClaimToken(t, root.Key, claim.RoleArchitect)
	machine, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: architect, Project: "legion", Tree: root.Tree,
		TreeEpoch: 1, Issue: root.Key, Role: claim.RoleArchitect, Generation: 3, State: supervise.StateFailed,
		Session: retroAgentSession, SessionFile: sessionFileOf(retroAgentSession), Failure: "the pod was evicted",
		FailureCause: supervise.CauseDied})
	if err != nil {
		t.Fatalf("record the failed architect of %s: %v", root.Key, err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(architect, fake.NewConn())
	run := r.openRetroAfterClose(root, architect)

	launches := func() int {
		n := 0
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect {
				n++
			}
		}
		return n
	}
	var ranOut supervise.Claim
	hookLaunches := -1
	refused := errors.New("the runtime refuses this launch")
	r.runner.trees = &reopenHook{outboxTrees: r.runner.trees, hook: func() {
		r.rt.ScriptSpawn(fake.SpawnResult{Err: refused})
		r.rt.ScriptResume(fake.SpawnResult{Err: refused})
		_ = machine.Handle(r.ctx, supervise.RequestRetry{Claim: architect})
		testwait.Returns(t, "the retry's decisions in flight to end", machine.Wait)
		ranOut, hookLaunches = machine.Claim(), launches()
	}}
	row := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer,
		Claim: architect, Generation: root.Generation, RetroRun: run, Task: retroTaskLine(root)}, time.Now())
	row.ID = 75

	err = r.runner.execute(r.ctx, row)
	if hookLaunches < 0 {
		t.Fatalf("premise: the owner's retro start of %s's architect returned %v and never reopened the tree, so the claim never ran out during it",
			root.Key, err)
	}
	if !rootArchitectRanOut(ranOut) || !strings.HasPrefix(ranOut.Failure, launchesRanOut+": ") || hookLaunches < 1 {
		t.Fatalf("premise: during the start the retry left %s's architect %s (%q) at generation %d after %d launches; want it failed as its launch failures ran out after a launch",
			root.Key, ranOut.State, ranOut.Failure, ranOut.Generation, hookLaunches)
	}
	got := machine.Claim()
	if err != nil || launches() != hookLaunches || got.State != supervise.StateFailed || got.Generation != ranOut.Generation {
		t.Errorf("the owner's retro start of %s's architect, whose claim ran out during the start at generation %d, returned %v, "+
			"launched it %d more times, and left its claim %s at generation %d; want no launch and the claim failed at generation %d",
			root.Key, ranOut.Generation, err, launches()-hookLaunches, got.State, got.Generation, ranOut.Generation)
	}
}
