package sandbox

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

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

func TestOnlyTheClustersOwnAnswerSaysThatATaskHasNoSandbox(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	spec.Generation = 17
	loc := g.spawn(spec)
	sandboxes := schema.GroupResource{Group: sandboxGVR.Group, Resource: sandboxGVR.Resource}
	var answer error
	g.dyn.PrependReactor("get", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		return answer != nil, nil, answer
	})
	for _, tc := range []struct {
		name          string
		answer        error
		found, failed bool
	}{
		{name: "the cluster knows it", found: true},
		{name: "a proxy answers 404", failed: true,
			answer: apierrors.NewGenericServerResponse(http.StatusNotFound, "get", sandboxes, loc.Sandbox.Name, "404 page not found", 0, true)},
		{name: "the cluster does not know it", answer: apierrors.NewNotFound(sandboxes, loc.Sandbox.Name)},
	} {
		answer = tc.answer
		if _, found, err := g.r.FindTaskProcess(g.ctx, spec.Claim, spec.Generation); found != tc.found || (err != nil) != tc.failed {
			t.Errorf("%s: the process of a connected launcher is found %t with error %v, want %t and an error %t", tc.name, found, err, tc.found, tc.failed)
		}
	}
}

func TestSandboxTaskScopeEndRequiresLossOfTheRecordedTerminatedPodAfterRestart(t *testing.T) {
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
	restarted := secondRuntime(t, g, func(o *Options) { o.BootTimeout, o.TerminationGrace = time.Second, time.Millisecond })()
	if proven, err := restarted.TaskScopeEnd(g.ctx, loc, spec.Generation); err != nil || proven {
		t.Fatalf("the terminated container with its pod still present proved closure: %t, %v", proven, err)
	}
	if proven, err := restarted.NativeTaskScopeEnd(g.ctx, loc, spec.Generation, nil); err != nil || proven {
		t.Fatalf("native closure with its pod still present: %t, %v", proven, err)
	}
	if err := restarted.StopTaskScope(g.ctx, loc, spec.Generation); err == nil {
		t.Fatal("a stop without a launcher accepted terminal pod status")
	}
	g.setHold(true)
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, loc.Sandbox.Name); err != nil {
		t.Fatal(err)
	}
	if proven, err := restarted.TaskScopeEnd(g.ctx, loc, spec.Generation); err != nil || !proven {
		t.Fatalf("the exact pod is gone: %t, %v", proven, err)
	}
	if err := restarted.StopTaskScope(g.ctx, loc, spec.Generation); err != nil {
		t.Fatalf("release using the same process proof: %v", err)
	}
}

func TestTerminalPodNeedsProofOfTheRolesEnd(t *testing.T) {
	t.Parallel()
	const roles = runtime.IssuePodContainer
	stopped := corev1.ContainerStatus{Name: roles, State: corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{ExitCode: 137},
	}}
	running := corev1.ContainerStatus{Name: roles, State: corev1.ContainerState{
		Running: &corev1.ContainerStateRunning{},
	}}
	otherRunning := running
	otherRunning.Name = "other-role"
	otherStopped := stopped
	otherStopped.Name = "other-role"

	for _, tc := range []struct {
		name       string
		node       string
		statuses   []corev1.ContainerStatus
		gone       bool
		twoRoles   bool
		namedEnded bool
		allEnded   bool
	}{
		{name: "failed with running role", node: "node", statuses: []corev1.ContainerStatus{running}},
		{name: "failed with terminated role", node: "node", statuses: []corev1.ContainerStatus{stopped}, namedEnded: true, allEnded: true},
		{name: "failed before scheduling", namedEnded: true, allEnded: true},
		{name: "failed after scheduling with no status", node: "node"},
		{name: "pod gone", gone: true, namedEnded: true, allEnded: true},
		{name: "one of two roles still running", node: "node", twoRoles: true, statuses: []corev1.ContainerStatus{stopped, otherRunning}, namedEnded: true},
		{name: "one of two roles missing status", node: "node", twoRoles: true, statuses: []corev1.ContainerStatus{otherStopped}},
		{name: "both roles terminated", node: "node", twoRoles: true, statuses: []corev1.ContainerStatus{stopped, otherStopped}, namedEnded: true, allEnded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pod *corev1.Pod
			if !tc.gone {
				pod = &corev1.Pod{
					Spec:   corev1.PodSpec{NodeName: tc.node, Containers: []corev1.Container{{Name: roles}}},
					Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: tc.statuses},
				}
				pod.UID = "recorded-pod"
				if tc.twoRoles {
					pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: "other-role"})
				}
			}
			if ended, _ := taskScopeEndedInPod(pod, roles, time.Time{}); ended != tc.namedEnded {
				t.Errorf("named role ended %t, want %t", ended, tc.namedEnded)
			}
			if ended, _ := taskScopeEndedInPod(pod, "", time.Time{}); ended != tc.allEnded {
				t.Errorf("all roles ended %t, want %t", ended, tc.allEnded)
			}
		})
	}
}

func TestPreparedTaskStartUsesOnlyContainerEvidenceForItsGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		startAfter time.Duration
		sharedPID  bool
		hostPID    bool
		noTime     bool
		absent     bool
		terminal   bool
		child      bool
	}{
		{name: "restart after preparation", startAfter: time.Second, absent: true},
		{name: "restart before preparation", startAfter: -time.Second},
		{name: "shared PID namespace", startAfter: time.Second, sharedPID: true},
		{name: "host PID namespace", startAfter: time.Second, hostPID: true},
		{name: "no preparation time", startAfter: time.Second, noTime: true},
		{name: "terminal pod with earlier termination", startAfter: -time.Second, terminal: true},
		{name: "terminal pod with fresh termination", startAfter: time.Second, terminal: true, absent: true},
		{name: "terminal pod with fresh termination and a reported child", startAfter: time.Second, terminal: true, child: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			container := restartedContainer(runtime.IssuePodContainer, outOfMemoryEnd)
			phase := corev1.PodRunning
			eventAt := metav1.NewTime(rigNow.Add(tc.startAfter))
			if tc.terminal {
				phase = corev1.PodFailed
				container.State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{FinishedAt: eventAt}}
			} else {
				container.State.Running.StartedAt = eventAt
			}
			name := SandboxName(workerToken)
			labels := claimLabels(claim.RoleTester)
			pod := podObject(name, recorded, sandboxUID, labels, oneContainerStatus(phase, container))
			pod.Spec.HostPID = tc.hostPID
			pod.Spec.ShareProcessNamespace = new(tc.sharedPID)
			g := newRig(t, []k8sruntime.Object{pod}, withoutController())
			loc := rolesLocator(workerToken, recorded)
			loc.PreparedOn = &runtime.LauncherConnection{LauncherID: "old-launcher", ConnectionID: "old-connection"}
			if !tc.noTime {
				loc.PreparedOn.PreparedAt = rigNow
			}
			if tc.child {
				g.reportLauncher(workerToken, shimwire.LauncherState{
					Child: &shimwire.LauncherChild{Generation: loc.Sandbox.Generation, PID: 42},
				})
			}
			found, absent, err := g.r.ReadPreparedTaskStart(g.ctx, loc)
			if found != tc.child || absent != tc.absent || err != nil {
				t.Fatalf("prepared start found %t, absent %t, error %v, want found %t and absent %t", found, absent, err, tc.child, tc.absent)
			}
		})
	}
}

func TestAPodThatTheClusterNoLongerKnowsHasEndedItsTask(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	spec.Generation = 17
	loc := g.spawn(spec)
	// A stop waits this long for a launcher that is not connected.
	restarted := secondRuntime(t, g, func(o *Options) { o.BootTimeout = 100 * time.Millisecond })()
	var unread, astray, signIn atomic.Bool
	g.kube.PrependReactor("get", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		if signIn.Load() {
			return true, &corev1.Pod{}, nil
		}
		if astray.Load() {
			return true, nil, apierrors.NewGenericServerResponse(http.StatusNotFound, "get", schema.GroupResource{Resource: "pods"}, loc.Sandbox.Name, "404 page not found", 0, true)
		}
		return unread.Load(), nil, apierrors.NewInternalError(errors.New("the cluster does not answer"))
	})
	want := func(state string, loc runtime.Locator, ended bool) {
		t.Helper()
		proven, err := restarted.TaskScopeEnd(g.ctx, loc, spec.Generation)
		if proven != ended || (err != nil) != (unread.Load() || astray.Load() || signIn.Load()) {
			t.Errorf("%s: the end is proven %t with error %v, want %t", state, proven, err, ended)
		}
		if err := restarted.StopTaskScope(g.ctx, loc, spec.Generation); (err == nil) != ended {
			t.Errorf("%s: the stop answered %v, want proof %t", state, err, ended)
		}
	}
	want("the pod runs and its launcher is not connected", loc, false)
	astray.Store(true)
	want("a proxy answers 404 in the place of the cluster", loc, false)
	astray.Store(false)
	signIn.Store(true)
	want("a proxy answers 200 with JSON that is no pod", loc, false)
	signIn.Store(false)
	earlier, sandbox := loc, *loc.Sandbox
	sandbox.PodUID = "an-earlier-pod-of-the-name"
	earlier.Sandbox, earlier.Incarnation = &sandbox, runtime.SandboxIncarnation(sandbox.PodUID, spec.Generation)
	want("the name has a later pod", earlier, true)
	unread.Store(true)
	want("the cluster does not answer for the later pod", earlier, false)
	unread.Store(false)
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, loc.Sandbox.Name); err != nil {
		t.Fatal(err)
	}
	unread.Store(true)
	want("the cluster does not answer for the deleted pod", loc, false)
	unread.Store(false)
	want("the pod is deleted", loc, true)
}

// TestEachProofOfOneGenerationsEndHasAnIDOfItsOwn matters when two tasks ask at one time: the
// launcher's connection keeps one waiter for each ID, so the first of two with one ID hears nothing.
func TestEachProofOfOneGenerationsEndHasAnIDOfItsOwn(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	loc := g.spawn(spec)
	scripted := g.scriptedStartLauncher(spec.Claim, spec.Generation, func(shimwire.LauncherStart) *shimwire.LauncherStartResult { return nil })
	scripted.withholdProof.Store(true)
	g.eventually("the runtime to hold the scripted launcher's first state", func() bool {
		_, ready := g.r.launchers.State(spec.Claim, loc.Sandbox.PodUID)
		return ready
	})
	var ids [2]string
	for i := range ids {
		if err := g.r.StopTaskScope(g.ctx, loc, spec.Generation); err == nil {
			t.Fatal("a launcher that gave no proof counted as one that did")
		}
		stop := scripted.stop(t, spec.Generation)
		if ids[i] = stop.ID; !stop.ProveScope {
			t.Fatalf("the stop asked for no proof: %+v", stop)
		}
	}
	if ids[0] == ids[1] {
		t.Fatalf("both stops have the ID %q", ids[0])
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
		name                string
		worktrees           bool
		revision            string
		program             string
		shared              bool
		obstructed          bool
		checkoutDisposition shimwire.StartDisposition
	}{
		{name: "earlier launcher with a recorded revision", revision: "0123456789012345678901234567890123456789"},
		{name: "earlier launcher with no recorded revision"},
		{name: "worktree launcher", worktrees: true, revision: "0123456789012345678901234567890123456789"},
		{name: "worktree launcher with no recorded revision", worktrees: true},
		{name: "shared legacy role", shared: true},
		{name: "shared Claude program", shared: true, program: shimwire.AgentProgramClaudeCode},
		{name: "assigned Claude program", worktrees: true, program: shimwire.AgentProgramClaudeCode, revision: "0123456789012345678901234567890123456789"},
		{name: "obstructed Claude checkout", worktrees: true, program: shimwire.AgentProgramClaudeCode, revision: "0123456789012345678901234567890123456789", obstructed: true, checkoutDisposition: shimwire.StartNotStarted},
		{name: "obstructed Claude checkout with cleanup unproved", worktrees: true, program: shimwire.AgentProgramClaudeCode, revision: "0123456789012345678901234567890123456789", obstructed: true, checkoutDisposition: shimwire.StartMayHaveRun},
		{name: "obstructed Claude checkout without a disposition", worktrees: true, program: shimwire.AgentProgramClaudeCode, revision: "0123456789012345678901234567890123456789", obstructed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, func(g *rig, _ *Options) {
				g.taskWorktrees, g.refuseTaskCheckout = tc.worktrees, tc.obstructed
				g.checkoutDisposition = tc.checkoutDisposition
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
				proven := tc.checkoutDisposition == shimwire.StartNotStarted
				if loc.Sandbox != nil || len(starts) != 1 || err == nil ||
					errors.As(err, &mismatch) != proven ||
					proven && mismatch.CheckoutMismatchRevision() != tc.revision ||
					errors.Is(err, runtime.ErrNoProcessStarted) != proven {
					t.Fatalf("failed checkout = %+v, %v, %d start requests, want checkout mismatch and no-process proof only when cleanup is known", loc, err, len(starts))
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

func (orderedTaskAgentRuns) CallLimits() shimwire.LauncherCallLimits {
	return shimwire.LauncherCallLimits{}
}
