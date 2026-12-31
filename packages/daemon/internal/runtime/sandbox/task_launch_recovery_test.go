package sandbox

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestSandboxFindsTheRecordedTaskGenerationAfterDaemonRestart(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	spec.Generation = 17
	loc := g.spawn(spec)
	restarted := restartedUnder(t, g, func(*Options) {}, loc)
	finder, ok := any(restarted).(interface {
		FindTaskProcess(context.Context, claim.Token, uint64) (runtime.Locator, bool, error)
	})
	if !ok {
		t.Fatal("the restarted sandbox runtime cannot find a task process without a locator")
	}
	recovered, found, err := finder.FindTaskProcess(g.ctx, spec.Claim, spec.Generation)
	if err != nil || !found || recovered.Incarnation != loc.Incarnation || recovered.Sandbox == nil || *recovered.Sandbox != *loc.Sandbox {
		t.Fatalf("recover generation %d = %+v, %t, %v, want %+v", spec.Generation, recovered, found, err, loc)
	}
	if other, found, err := finder.FindTaskProcess(g.ctx, spec.Claim, spec.Generation-1); err != nil || found {
		t.Fatalf("wrong generation recovered %+v, %t, %v", other, found, err)
	}
}

func TestSandboxTaskScopeEndUsesTheRecordedTerminatedPodAfterRestart(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	spec.Generation = 17
	loc := g.spawn(spec)
	g.editPod(loc.Sandbox.Name, "the original pod and its roles container to end", func(pod *corev1.Pod) {
		pod.Status.Phase = corev1.PodFailed
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name:  loc.Sandbox.Container,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137}},
		}}
	})
	restarted := secondRuntime(t, g, func(*Options) {})()
	if proven, err := restarted.TaskScopeEnd(g.ctx, loc, spec.Generation); err != nil || !proven {
		t.Fatalf("recover process end without stopping from the original terminated pod: %t, %v", proven, err)
	}
	if err := restarted.StopTaskScope(g.ctx, loc, spec.Generation); err != nil {
		t.Fatalf("release using the same process proof: %v", err)
	}
	wrong := loc
	otherPod := *loc.Sandbox
	otherPod.PodUID = "a-different-pod-uid"
	wrong.Sandbox = &otherPod
	wrong.Incarnation = runtime.SandboxIncarnation(otherPod.PodUID, spec.Generation)
	if proven, err := restarted.TaskScopeEnd(g.ctx, wrong, spec.Generation); proven || err == nil {
		t.Fatalf("the same pod name with a different UID certified scope end: %t, %v", proven, err)
	}
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, loc.Sandbox.Name); err != nil {
		t.Fatal(err)
	}
	if proven, err := restarted.TaskScopeEnd(g.ctx, loc, spec.Generation); proven || err == nil {
		t.Fatalf("a missing pod certified scope end: %t, %v", proven, err)
	}
	if err := restarted.StopTaskScope(g.ctx, loc, spec.Generation); err == nil {
		t.Fatal("a missing pod without launcher proof certified that the scope ended")
	}
}

func TestSandboxReportsCheckoutMismatchOnlyForTheExactSetupExit(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	spec.Generation = 17
	loc := g.spawn(spec)
	for _, tc := range []struct {
		name       string
		generation uint64
		code       int
		want       runtime.DeathCauseKind
	}{
		{"missing checkout", spec.Generation, shimwire.LauncherExitMissingCheckout, runtime.DeathMissingCheckout},
		{"other setup failure", spec.Generation, shimwire.LauncherExitSetupFailed, ""},
		{"earlier launch", spec.Generation - 1, shimwire.LauncherExitMissingCheckout, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g.reportLauncher(spec.Claim, shimwire.LauncherState{
				LastExit: &shimwire.LauncherExit{Generation: tc.generation, Code: tc.code},
			})
			observed, err := g.r.Probe(t.Context(), loc)
			if err != nil || observed.Cause.Kind != tc.want {
				t.Fatalf("probe generation %d with launcher exit %+v = %+v, %v, want death cause %q",
					spec.Generation, tc, observed, err, tc.want)
			}
			if tc.generation == spec.Generation && observed.Kind != runtime.Gone {
				t.Fatalf("the requested generation’s exit returned %s, want the process ended", observed.Kind)
			}
		})
	}
}

func TestSandboxSendsWorktreeOnlyToTheCapableRoleInTheKeptPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		worktrees  bool
		revision   string
		program    string
		shared     bool
		obstructed bool
	}{
		{name: "earlier launcher with a recorded revision", revision: "0123456789012345678901234567890123456789"},
		{name: "earlier launcher with no recorded revision"},
		{name: "worktree launcher", worktrees: true, revision: "0123456789012345678901234567890123456789"},
		{name: "worktree launcher with no recorded revision", worktrees: true},
		{name: "shared legacy role", shared: true},
		{name: "shared Claude program", shared: true, program: shimwire.AgentProgramClaudeCode},
		{name: "assigned Claude program", worktrees: true, program: shimwire.AgentProgramClaudeCode, revision: "0123456789012345678901234567890123456789"},
		{name: "obstructed Claude checkout", worktrees: true, program: shimwire.AgentProgramClaudeCode, revision: "0123456789012345678901234567890123456789", obstructed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, func(g *rig, _ *Options) {
				g.taskWorktrees, g.refuseTaskCheckout = tc.worktrees, tc.obstructed
				if tc.program != "" {
					g.agentPrograms = []string{tc.program}
				}
			})
			if tc.program != "" {
				g.r.launchers.AgentRuns = orderedTaskAgentRuns{}
			}
			sibling := g.spawn(workerSpec(t))
			spec := testSpec(t, otherToken, claim.RoleReviewer, testTree)
			if tc.program != "" {
				spec = testSpec(t, implementerToken, claim.RoleImplementer, testTree)
				spec.AgentProgram, spec.Backend = tc.program, runtime.BackendClaude
			}
			if !tc.shared {
				spec.TaskWorktree = &runtime.TaskWorktree{
					Name: claim.TaskBranch(spec.Issue, "assigned"), Revision: tc.revision,
				}
			}
			g.launcher(spec.Claim)
			loc, err := g.r.Spawn(g.ctx, spec)
			var starts []shimwire.LauncherStart
			for _, frame := range g.sent(spec.Claim) {
				if start, ok := frame.(shimwire.LauncherStart); ok {
					starts = append(starts, start)
				}
			}
			switch {
			case tc.obstructed:
				var mismatch runtime.MissingCheckout
				if loc.Sandbox != nil || !errors.As(err, &mismatch) || mismatch.CheckoutMismatchRevision() != tc.revision || len(starts) != 1 {
					t.Fatalf("failed checkout = %+v, %v, %d start requests, want a typed refusal of %s", loc, err, len(starts), tc.revision)
				}
			case tc.worktrees || tc.shared:
				if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != sibling.Sandbox.PodUID || len(starts) != 1 {
					t.Fatalf("start into kept pod %s = %+v, %v, %d start requests", sibling.Sandbox.PodUID, loc, err, len(starts))
				}
				start := starts[0]
				dir := shimwire.EnvValue(start.Env, "LEGION_WORKSPACE")
				if dir == "" || start.Generation != spec.Generation {
					t.Fatalf("the start did not name its issue workspace and generation %d", spec.Generation)
				}
				name := shimwire.EnvValue(start.Env, workspace.TaskWorktreeNameVariable)
				revision := shimwire.EnvValue(start.Env, workspace.TaskWorktreeHeadVariable)
				wantDir := dir
				if tc.shared {
					if name != "" || revision != "" {
						t.Fatalf("shared attach requested a checkout of %s at %s", name, revision)
					}
				} else {
					if name != spec.TaskWorktree.Name || revision != spec.TaskWorktree.Revision ||
						shimwire.EnvValue(start.Env, workspace.TaskDefaultBranchVariable) != "main" {
						t.Fatalf("kept launcher got worktree %s at %s, want %+v", name, revision, spec.TaskWorktree)
					}
					wantDir, err = workspace.TaskDir(dir, spec.TaskWorktree.Name)
					if err != nil || wantDir == dir {
						t.Fatalf("derive a separate directory from %s: %s, %v", dir, wantDir, err)
					}
				}
				if tc.program != "" && (start.Agent == nil || start.Agent.Program != tc.program || start.Agent.Directory != wantDir) {
					t.Fatalf("agent order = %+v, want %s in %s", start.Agent, tc.program, wantDir)
				}
			default:
				var mismatch runtime.MissingCheckout
				hasMismatch := errors.As(err, &mismatch)
				if loc.Sandbox != nil || len(starts) != 0 || err == nil || hasMismatch != (tc.revision != "") {
					t.Fatalf("earlier launcher = %+v, %v, %d start requests, want a failure before sending a start and checkout mismatch only for a recorded revision",
						loc, err, len(starts))
				}
				if hasMismatch && mismatch.CheckoutMismatchRevision() != tc.revision {
					t.Fatalf("earlier launcher refused revision %q, want %q", mismatch.CheckoutMismatchRevision(), tc.revision)
				}
			}
			if obs, err := g.r.Probe(g.ctx, sibling); err != nil || obs.Kind != runtime.Alive || obs.Locator != sibling {
				t.Fatalf("the sibling's generation after the task launch = %+v, %v", obs, err)
			}
		})
	}
}

type orderedTaskAgentRuns struct{ launcherconn.AgentRuns }

func (orderedTaskAgentRuns) Ordered(context.Context, claim.Token, string, uint64, string) error {
	return nil
}

func (orderedTaskAgentRuns) AgentStateTold(claim.Token, string, uint64, shimwire.LauncherChild) {}
