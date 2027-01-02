package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestAChildThatLeavesItsTreeInATurnKeepsItsPodForItsNextTask: a person takes a child out of a live tree in Dispatch
// while its task worker is in a turn. The daemon makes it a tree of its own. Nothing cuts the turn. After the turn the
// worker stops, and the pod, its Sandbox and its disk stay, also through a cleanup of the old tree while the child
// waits for a slot. The task's next launch runs in the child's own tree, in that same Sandbox.
func TestAChildThatLeavesItsTreeInATurnKeepsItsPodForItsNextTask(t *testing.T) {
	t.Parallel()
	p := newChildTaskRig(t)
	prompt := filepath.Join(t.TempDir(), "implementer.md")
	if err := os.WriteFile(prompt, []byte("You are the implementer.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cluster := newIssueSandboxAPI()
	pods := issueSandboxRuntime(t, cluster, p.st)
	starts := make(chan shimwire.LauncherStart, 4)
	cluster.onPodReady = func(pod, uid string, roles map[string]string) {
		if key := roles[string(claim.RoleImplementer)]; key != "" {
			go func() { _ = readImplementerOrder(p.ctx, pods, pod, uid, key, starts) }()
		}
	}
	cluster.run(t)
	p.sup.deps.Runtime, p.sup.deps.Specs = pods, sandboxTaskSpecs{prompt: prompt}
	p.dispatch.change(func() { p.dispatch.snapshot.Attempts[0].Definition.Agent = string(claim.RoleImplementer) })
	p.deliverSettled()
	worker := p.launch().Claim
	first := testwait.Receive(t, "the first launch to start the worker", starts)
	readyClaimAs(t, p.sup, worker, claim.RoleImplementer, "ses-worker")
	machine, found := p.sup.Machine(worker)
	if !found {
		t.Fatal("the started worker has no machine")
	}
	if err := machine.Handle(p.ctx, supervise.StreamTurnStart{Claim: worker}); err != nil {
		t.Fatalf("start the worker's turn: %v", err)
	}
	name := sandbox.SandboxName(worker)
	uid, podUID, disk := cluster.uid(name), cluster.podUIDOf(name), cluster.diskID(name)
	if uid == "" || podUID == "" || disk == "" {
		t.Fatalf("the child's task has Sandbox %q, pod %q and disk %q, want all three", uid, podUID, disk)
	}
	kept := func(when string) {
		t.Helper()
		if _, deleted := cluster.deleted(name); deleted || !cluster.pod(name) || cluster.uid(name) != uid || cluster.podUIDOf(name) != podUID || cluster.diskID(name) != disk {
			t.Fatalf("%s the child has Sandbox %q, pod %q (running %t) and disk %q, deleted %t; want %q, %q and %q, all kept",
				when, cluster.uid(name), cluster.podUIDOf(name), cluster.pod(name), cluster.diskID(name), deleted, uid, podUID, disk)
		}
	}

	engine := workflow.New(p.w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admission := admit.New(p.w.records, engine, 2, "LEGION", quietLogger())
	p.w.engine, p.w.admission = engine, admission
	p.w.taskIssues.lifecycleHandlers = admit.Handlers(p.w.records, "LEGION", engine, admission)
	if _, err := p.st.Pool().Exec(p.ctx, `update issues set repo = $2, github_repo = $2, default_branch = 'main', dispatch_status = 'in_progress'
		where key = $1`, p.issue, pacedLaunchRepo); err != nil {
		t.Fatal(err)
	}
	const revision = pacedLaunchRevision + 1
	p.dispatch.change(func() {
		p.dispatch.snapshot.Parent, p.dispatch.snapshot.Revision = nil, revision
		p.dispatch.event = nativeStatusMove(p.issue, revision, dispatch.Actor{Kind: "user", ID: "a-person"}, "in_progress",
			map[string]any{"parent": nil, "changed": []string{"parent"}, "ancestors": []string{}, "resolved_repo": pacedLaunchRepo})
	})
	if err := p.w.taskIssues.reconcile(p.ctx, intake.IssueHint{Issue: p.issue, Revision: revision, Event: 1000 + revision, Kind: "issue.updated", ParentChanged: true}); err != nil {
		t.Logf("the pass that took the move returned %v", err)
	}
	select {
	case <-p.applied:
	case <-time.After(testwait.Poll):
	}
	if left := readIssue(t, p.st.Pool(), p.issue); left == nil || left.Tree != p.issue || left.Status != "todo" {
		t.Fatalf("after a person took the child out of %s the record holds %+v, want a tree of its own at todo", closedRetroRoot, left)
	}
	if c := machine.Claim(); c.State != supervise.StateWorking || c.Tree != closedRetroRoot {
		t.Fatalf("after the move the worker is %s in %s, want it in its turn in %s", c.State, c.Tree, closedRetroRoot)
	}

	runner := &outbox{project: p.project, dispatchProject: "LEGION", pool: p.st.Pool(), records: p.w.records, trees: p.st, supervisor: p.sup,
		log: quietLogger(), now: time.Now}
	runStops := func() (waiting int) {
		t.Helper()
		for _, stop := range p.theClosesStops() {
			if err := runner.execute(p.ctx, stop); errors.Is(err, wait.ErrWaiting) {
				waiting++
			} else if err != nil {
				t.Fatalf("run the move's %s row %s: %v", stop.Kind, stop.Payload, err)
			}
		}
		return waiting
	}
	if waiting := runStops(); waiting == 0 || machine.Claim().State != supervise.StateWorking {
		t.Fatalf("during the turn %d stops of the old tree wait and the worker is %s, want a stop that waits and the turn going on", waiting, machine.Claim().State)
	}
	kept("during the turn")
	endTurn(p.ctx, t, machine, worker)
	if waiting := runStops(); waiting != 0 || !machine.Claim().RunsNothing() {
		t.Fatalf("after the turn %d stops wait and the worker is %s, want it stopped", waiting, machine.Claim().State)
	}
	kept("after the worker stopped")

	if err := pods.CleanupTree(p.ctx, closedRetroRoot); err != nil {
		t.Logf("the cleanup of the old tree returned %v", err)
	}
	for range 2 {
		if err := pods.ReconcileOrphans(p.ctx, nil, 0); err != nil {
			t.Fatal(err)
		}
	}
	kept("while it waits for its slot, after a cleanup of the old tree and two sweeps")

	if err := store.Transact(p.ctx, p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return p.w.records.PutSlot(ctx, tx, record.Slot{Issue: p.issue, Index: 1, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.st.OpenTreeLifecycle(p.ctx, p.project, p.issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	p.secondLaunchWaits()
	p.deliverSettled()
	second := testwait.Receive(t, "the next launch to start the worker", starts)
	next := p.launch()
	stored, found, err := p.st.ReadClaim(p.ctx, next.Claim)
	if err != nil || !found || stored.Tree != p.issue || next.Launch != 2 || second.Generation <= first.Generation {
		t.Fatalf("the next launch is %d of %+v (found %t, %v), generation %d after %d; want launch 2 in tree %s in a new process",
			next.Launch, stored, found, err, second.Generation, first.Generation, p.issue)
	}
	kept("with its next task at work in its own tree")
	cluster.requireServed(t)
}
