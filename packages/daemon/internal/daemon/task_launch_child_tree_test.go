package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func newChildTaskRig(t *testing.T) *pacedLaunchRig {
	t.Helper()
	p := newProducingLaunchRig(t)
	p.asChildOf(closedRetroRoot)
	if _, err := p.st.OpenTreeLifecycle(p.ctx, p.project, closedRetroRoot, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *pacedLaunchRig) startsInTree(want string) {
	p.t.Helper()
	calls := p.rt.CallsOf("Spawn")
	if len(calls) != 1 {
		p.t.Fatalf("the task got %d processes, want one", len(calls))
	}
	if spawned, stored := calls[0].Spec.Tree, p.workersTree(); spawned != want || stored != want {
		p.t.Fatalf("the worker started in tree %s and is stored in %s, want %s", spawned, stored, want)
	}
}

func (p *pacedLaunchRig) workersTree() string {
	p.t.Helper()
	c, found, err := p.st.ReadClaim(p.ctx, p.launch().Claim)
	if err != nil || !found {
		p.t.Fatalf("read the worker's claim: found %t, %v", found, err)
	}
	return c.Tree
}

func TestATaskWorkerStartsInTheTreeOfItsIssue(t *testing.T) {
	t.Parallel()
	t.Run("a child", func(t *testing.T) {
		t.Parallel()
		p := newChildTaskRig(t)
		p.deliverSettled()
		p.startsInTree(closedRetroRoot)
	})
	t.Run("a root", func(t *testing.T) {
		t.Parallel()
		p := newProducingLaunchRig(t)
		p.deliverSettled()
		p.startsInTree(custodyTestIssue)
	})
	t.Run("a child that left its root while its worker waited", func(t *testing.T) {
		t.Parallel()
		p := newChildTaskRig(t)
		p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
		p.deliverSettled()
		if tree := p.workersTree(); tree != closedRetroRoot {
			t.Fatalf("the waiting worker is in tree %s, want %s", tree, closedRetroRoot)
		}
		if _, err := p.st.Pool().Exec(p.ctx, `update issues set tree = key, parent = null where key = $1`, p.issue); err != nil {
			t.Fatal(err)
		}
		p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
		p.nextPacedRead(1)
		p.startsInTree(custodyTestIssue)
	})
}

func TestATaskOfAnIssueWithNoRecordedTreeStartsFromAPacedReadOnceTheTreeIsRecorded(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	keyTheIssuesRow := func(from, to string) {
		t.Helper()
		if row, err := p.st.Pool().Exec(p.ctx, `update issues set key = $2 where key = $1`, from, to); err != nil || row.RowsAffected() != 1 {
			t.Fatalf("give the row of %s the key %s: %d rows, %v", from, to, row.RowsAffected(), err)
		}
	}
	const anotherIssue = "LEGION-999"
	keyTheIssuesRow(p.issue, anotherIssue)

	p.deliverSettled()
	if spawned := p.rt.CallsOf("Spawn"); len(spawned) != 0 {
		t.Fatalf("a task of an issue with no recorded tree got %d processes, want none", len(spawned))
	}
	if !p.w.taskIssues.owesRetry() {
		t.Fatal("the task of an issue with no recorded tree owes no paced read, so nothing starts it once the tree is recorded")
	}
	const line = "task launch: its issue has no recorded tree yet; its claim waits for the next paced read of the issue"
	if lines := loggedLines(t, p.logs.String(), line); len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["issue"] != p.issue {
		t.Fatalf("the log says of the waiting task %v, want one warning that names %s", lines, p.issue)
	}

	keyTheIssuesRow(anotherIssue, p.issue)
	p.nextPacedRead(0)
	p.started(pacedLaunchHead)
	p.startsInTree(p.issue)
}

type podWithoutTheWorkersLauncher struct{ *fake.Runtime }

func (podWithoutTheWorkersLauncher) FindTaskProcess(_ context.Context, worker claim.Token, _ uint64) (runtime.Locator, bool, error) {
	return runtime.Locator{}, false, fmt.Errorf("the launcher of %s has not reported its process in pod old", worker)
}

func TestAWorkerWaitsUnchargedWhileItsIssuesPreviousTreeHoldsTheSandbox(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		refusal error
		line    string
	}{
		"another tree holds the issue's Sandbox":     {runtime.ErrPreviousTreeInUse, "task launch: another tree holds its issue's Sandbox"},
		"the launch names a tree its issue has left": {runtime.ErrLaunchOfLeftTree, "task launch: its issue left the tree the launch names"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProducingLaunchRig(t)
			p.sup.deps.Runtime = podWithoutTheWorkersLauncher{p.rt}
			held := fake.SpawnResult{Err: fmt.Errorf("launch the worker: %w", row.refusal)}
			const waits = 4
			p.rt.ScriptSpawn(held, held, held, held)
			stored := func() supervise.Claim {
				t.Helper()
				c, found, err := p.st.ReadClaim(p.ctx, p.launch().Claim)
				if err != nil || !found {
					t.Fatalf("read the worker's claim: found %t, %v", found, err)
				}
				return c
			}
			p.deliverSettled()
			for tries := 1; tries <= waits; tries++ {
				c, warnings := stored(), loggedLines(t, p.logs.String(), row.line)
				if c.State != supervise.StateQueued || c.Locator != nil || c.Budgets.LaunchFailures != 0 ||
					len(p.rt.CallsOf("Spawn")) != tries || len(warnings) != tries {
					t.Fatalf("after %d tries the worker's claim = %+v with %d spawns and %d warnings, want it queued with none charged and a warning each",
						tries, c, len(p.rt.CallsOf("Spawn")), len(warnings))
				}
				p.nextPacedRead(p.dispatch.asked())
			}
			c, launch := stored(), p.launch()
			if c.Locator == nil || c.Budgets.LaunchFailures != 0 || launch.EndedAt != nil || launch.ProcessGeneration != c.Generation ||
				len(p.rt.CallsOf("Spawn")) != waits+1 || p.w.taskIssues.owesRetry() {
				t.Fatalf("once the launch could go, the claim = %+v and its launch = %+v after %d spawns, want the worker started once",
					c, launch, len(p.rt.CallsOf("Spawn")))
			}
		})
	}
}

func TestAPassSettlesWhereThePreviousTreeHoldsTheSandboxOfALaunchThatEnded(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	p.sup.deps.Runtime = podWithoutTheWorkersLauncher{p.rt}
	p.rt.OnSpawn = func(ctx context.Context) error {
		_, err := p.st.Pool().Exec(ctx, `update task_agent_launches set ended_at = now() where issue = $1`, p.issue)
		return errors.Join(err, fmt.Errorf("launch the worker: %w", runtime.ErrPreviousTreeInUse))
	}
	p.deliverSettled()
	if warnings := loggedLines(t, p.logs.String(), "task launch: another tree holds its issue's Sandbox"); len(warnings) != 1 || !p.w.taskIssues.owesRetry() {
		t.Fatalf("the pass logged %d waits for the previous tree and owes a paced read: %t; want one and a read", len(warnings), p.w.taskIssues.owesRetry())
	}
}

type sandboxTaskSpecs struct{ prompt string }

func (s sandboxTaskSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	launched, err := custodyPlacementSpecs{}.SpawnSpec(ctx, c)
	spec, specErr := issueLaunchSpecs{prompt: s.prompt}.SpawnSpec(ctx, c)
	spec.ReviewHead, spec.Repository = launched.ReviewHead, launched.Repository
	return spec, errors.Join(err, specErr)
}

func TestAWorkingChildsPodOutlivesTheOrphanSweep(t *testing.T) {
	t.Parallel()
	p := newChildTaskRig(t)
	prompt := filepath.Join(t.TempDir(), "implementer.md")
	if err := os.WriteFile(prompt, []byte("You are the implementer.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cluster := newIssueSandboxAPI()
	pods := issueSandboxRuntime(t, cluster, p.st)
	starts := make(chan shimwire.LauncherStart, 1)
	cluster.onPodReady = func(pod, uid string, roles map[string]string) {
		if key := roles[string(claim.RoleImplementer)]; key != "" {
			go func() { _ = readImplementerOrder(p.ctx, pods, pod, uid, key, starts) }()
		}
	}
	cluster.run(t)
	p.sup.deps.Runtime, p.sup.deps.Specs = pods, sandboxTaskSpecs{prompt: prompt}
	p.dispatch.change(func() { p.dispatch.snapshot.Attempts[0].Definition.Agent = string(claim.RoleImplementer) })
	p.deliverSettled()

	name := sandbox.SandboxName(p.launch().Claim)
	uid := cluster.uid(name)
	if uid == "" || !cluster.pod(name) {
		t.Fatalf("the child's task started no pod:\n%s", p.logs.String())
	}
	for range 2 {
		if err := pods.ReconcileOrphans(p.ctx, nil, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, deleted := cluster.deleted(name); deleted || cluster.uid(name) != uid || !cluster.pod(name) {
		t.Fatalf("the orphan sweep took the pod of a child that works: deleted %t, Sandbox %q, want %q", deleted, cluster.uid(name), uid)
	}
	tree := readIssue(t, p.st.Pool(), p.issue).Tree
	if err := pods.SuspendIssue(p.ctx, p.issue, tree, func(context.Context) (bool, error) { return true, nil }); err != nil {
		t.Fatalf("a close in the child's tree cannot suspend its Sandbox: %v", err)
	}
	if cluster.pod(name) {
		t.Fatal("the child's pod still runs after its suspension")
	}
	cluster.requireServed(t)
}

func TestTheDaemonsStartPutsAChildsTaskWorkerIntoItsIssuesTree(t *testing.T) {
	t.Parallel()
	pool, cfg, o, _ := startedAgainDaemon(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root, child := cfg.Project+"-1", cfg.Project+"-2"
	architect, architectErr := claim.NewToken(project, root, claim.RoleArchitect)
	implementer, err := claim.NewToken(project, child, claim.RoleImplementer)
	if err := errors.Join(architectErr, err); err != nil {
		t.Fatal(err)
	}
	idle := func(token claim.Token, issue string, role claim.Role) supervise.Claim {
		return supervise.Claim{Token: token, Project: project, Tree: root, Issue: issue, Role: role, Generation: 1,
			State: supervise.StateIdle, Session: "ses_" + string(role), SessionFile: filepath.Join(cfg.StateDir, string(role)+".jsonl"),
			PluginContract: api.DaemonAPIVersion(), Locator: workingPane(token)}
	}
	seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, root, root, phase.Implementing), idle(architect, root, claim.RoleArchitect))
	seedSlottedMember(t, cfg.PostgresDSN, startedAgainIssue(cfg, child, root, phase.Implementing), idle(implementer, child, claim.RoleImplementer))
	for _, statement := range []string{
		`update claims set tree = issue where token = '` + string(implementer) + `'`,
		`insert into task_issue_custody (issue) values ('` + child + `')`,
		`insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run)
			select issue, 'build', gen_random_uuid(), 1, '` + string(implementer) + `', team_run from task_issue_custody`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, token := range []claim.Token{architect, implementer} {
		writePrompt(t, cfg, token)
	}
	startDaemon(t, cfg, o)
	if tree := storedClaim(t, cfg, implementer).Tree; tree != root {
		t.Fatalf("after the daemon's start the child's task worker is in tree %s, want %s", tree, root)
	}
}
