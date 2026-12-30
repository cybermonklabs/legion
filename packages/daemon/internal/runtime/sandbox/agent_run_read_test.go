package sandbox

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

func TestAWorkspaceReadIsLeftToTheLauncherOnlyForTheAgentRunItRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		recorded uint64
		launcher bool
	}{
		{name: "the run its launcher reports", recorded: 1, launcher: true},
		{name: "control: a run of a shim", recorded: 0},
		{name: "control: a later run than its launcher reports", recorded: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := &recordedAgentRun{}
			g := newRig(t, nil, withOptions(func(o *Options) { o.AgentRuns = runs }))
			loc := g.spawn(workerSpec(t))
			pod := loc.Sandbox.PodUID
			g.store.mu.Lock()
			g.store.claims = []supervise.Claim{{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &loc}}
			g.store.mu.Unlock()
			launcherReads := readingLauncherOf(t, g, workerToken,
				shimwire.LauncherHello{LauncherID: "agent", PodUID: pod, ReadsWorkspace: true, AgentPrograms: []string{shimwire.AgentProgramClaudeCode}},
				shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1, PID: 42}})
			shim := fake.NewConn()
			shim.SetUnpushedWork(runtime.UnpushedWork{Commits: 1})
			shim.SetWorkspaceWork(runtime.WorkspaceWork{Count: 1})
			g.conns.Register(workerToken, shim)
			if tc.recorded != 0 {
				runs.run = &taskway.Run{Generation: tc.recorded, PodUID: pod}
			}

			unpushed, err := g.r.ReadUnpushed(g.ctx, runtime.UnpushedRead{Issue: testTree}, workerToken)
			if left := errors.Is(err, taskway.ErrLauncherReadsWorkspace); left != tc.launcher || !left && (err != nil || unpushed.Commits != 1) {
				t.Fatalf("the read of unpushed work = %+v, %v; want it left to the launcher: %t", unpushed, err, tc.launcher)
			}
			if _, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil); err != nil {
				t.Fatalf("the ordinary read: %v", err)
			}
			wantShim := 1
			if tc.launcher {
				wantShim = 0
			}
			asked, counted := len(shim.UnpushedReads()), len(shim.WorkspaceWorkReads())
			if asked != wantShim || counted != wantShim || int(launcherReads.Load()) != 1-wantShim {
				t.Fatalf("the shim answered %d reads of unpushed work and %d ordinary ones, and the launcher %d; want %d, %d and %d",
					asked, counted, launcherReads.Load(), wantShim, wantShim, 1-wantShim)
			}
		})
	}
}

func TestAWorkspaceReadIsLeftToTheLauncherOfAnAgentRunThatHasNoConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		recorded bool
		otherPod bool
		dead     bool
		launcher bool
	}{
		{name: "its launcher is away", recorded: true, launcher: true},
		{name: "its launcher is connected and the agent died", recorded: true, dead: true, launcher: true},
		{name: "control: a run of a shim that is gone"},
		{name: "control: an agent run of another pod", recorded: true, otherPod: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := &recordedAgentRun{}
			g := newRig(t, nil, withOptions(func(o *Options) { o.AgentRuns = runs }))
			loc := g.spawn(workerSpec(t))
			pod := loc.Sandbox.PodUID
			g.store.mu.Lock()
			g.store.claims = []supervise.Claim{{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &loc}}
			g.store.mu.Unlock()
			if tc.dead {
				readingLauncherOf(t, g, workerToken,
					shimwire.LauncherHello{LauncherID: "agent", PodUID: pod, ReadsWorkspace: true, AgentPrograms: []string{shimwire.AgentProgramClaudeCode}},
					shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1}})
			}
			if tc.recorded {
				runs.run = &taskway.Run{Generation: 1, PodUID: pod}
			}
			if tc.otherPod {
				runs.run.PodUID = "another-pod"
			}
			_, err := g.r.ReadUnpushed(g.ctx, runtime.UnpushedRead{Issue: testTree}, workerToken)
			if err == nil || errors.Is(err, taskway.ErrLauncherReadsWorkspace) != tc.launcher {
				t.Fatalf("the read of unpushed work answered %v; want an error that leaves it to the launcher: %t", err, tc.launcher)
			}
		})
	}
}

type recordedAgentRun struct {
	AgentRuns
	run *taskway.Run
}

func (r *recordedAgentRun) AgentRun(claim.Token) (taskway.Run, bool) {
	if r.run == nil {
		return taskway.Run{}, false
	}
	return *r.run, true
}

func (r *recordedAgentRun) AgentStateTold(claim.Token, string, uint64, shimwire.LauncherChild) {}
