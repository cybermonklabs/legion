package sandbox

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func inInit(init corev1.ContainerStatus) *corev1.Pod {
	pod := runningPod(workerToken, recorded, claim.RoleTester)
	pod.Spec.InitContainers = []corev1.Container{{Name: initContainer}}
	pod.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{init}}
	return pod
}

var failedInitStatuses = map[string]corev1.ContainerStatus{
	"workspace-init terminated with an error": terminated(initContainer, 1, "Error"),
	"workspace-init restarting after an error": {Name: initContainer,
		State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}},
}

func TestSuspendOfAPodWhoseLauncherNeverConnectedReturnsAtOnce(t *testing.T) {
	t.Parallel()
	for name, status := range failedInitStatuses {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, []k8sruntime.Object{runningSandbox(t, workerToken, claim.RoleTester), inInit(status)}, withoutController(),
				withMeasuredBootTimeout(testwait.Bounded(t, time.Minute, time.Second)))
			loc := sandboxLocator(workerToken, recorded)
			if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &loc}}, time.Hour); err != nil {
				t.Fatal(err)
			}
			if _, ok := g.r.recorded(workerToken); !ok {
				t.Fatal("the tester is not in the watch before its Stop")
			}
			began := time.Now()
			err := g.r.Stop(g.ctx, loc)
			took := time.Since(began)
			if err != nil {
				t.Fatalf("Stop of a role whose launcher never connected = %v after %s, want nil at once", err, took)
			}
			if took >= g.opts.BootTimeout {
				t.Fatalf("Stop of a role whose launcher never connected took %s, want an answer before the boot timeout %s", took, g.opts.BootTimeout)
			}
			if _, ok := g.r.recorded(workerToken); ok {
				t.Fatal("Stop returned with the tester still in the watch")
			}
			if frames := g.sent(workerToken); len(frames) != 0 {
				t.Fatalf("Stop sent %v, want nothing: no launcher connected", frames)
			}
		})
	}
}

func TestSuspendOfAPodWhoseLauncherDialsAMovedStreamIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	g, loc := movedStreamRig(t)
	began := time.Now()
	err := g.r.Stop(g.ctx, loc)
	wantMovedStreamRefusal(t, g, loc, "Stop", err, time.Since(began))
}

func TestReleaseOfAPodWhoseLauncherDialsAMovedStreamIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	g, loc := movedStreamRig(t)
	began := time.Now()
	err := g.r.Release(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc})
	wantMovedStreamRefusal(t, g, loc, "Release", err, time.Since(began))
}

func movedStreamRig(t *testing.T) (*rig, runtime.Locator) {
	t.Helper()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	pod := podObject(name, recorded, sandboxUID, labels, corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
		Name: "roles", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	}}})
	pod.Spec.Containers = []corev1.Container{{Name: "roles", Image: testImage, Command: []string{"/opt/legion/bin/legion", "launcher", connectFlag, movedStreamURL}}}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), pod}, withoutController(),
		withMeasuredBootTimeout(testwait.Bounded(t, time.Minute, time.Second)))
	loc := rolesLocator(workerToken, recorded)
	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &loc}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, ok := g.r.recorded(workerToken); !ok {
		t.Fatal("the tester is not in the watch before its stop")
	}
	return g, loc
}

func wantMovedStreamRefusal(t *testing.T, g *rig, loc runtime.Locator, call string, err error, took time.Duration) {
	t.Helper()
	moved := movedAddress{connectFlag, movedStreamURL, testOptions().StreamURL}.String()
	if err == nil || !strings.Contains(err.Error(), moved) {
		t.Fatalf("%s of a role whose launcher dials a moved stream = %v after %s, want a refusal naming %q", call, err, took, moved)
	}
	if took >= g.opts.BootTimeout {
		t.Fatalf("%s of a role whose launcher dials a moved stream took %s, want its refusal before the boot timeout %s", call, took, g.opts.BootTimeout)
	}
	if watched, ok := g.r.recorded(workerToken); !ok || watched.Incarnation != loc.Incarnation {
		t.Fatalf("%s returned with the watch holding %+v (%t), want the tester's process %s still in it", call, watched, ok, loc.Incarnation)
	}
	if frames := g.sent(workerToken); len(frames) != 0 {
		t.Fatalf("%s sent %v, want nothing: no launcher connected", call, frames)
	}
}

func TestSuspendOfAConnectedLauncherStillWaitsForTheStop(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*rig, runtime.Locator){
		"its pod running": nil,
		"its pod back in workspace-init": func(g *rig, loc runtime.Locator) {
			g.editPod(loc.Sandbox.Name, "the pod store to see the pod back in workspace-init", func(p *corev1.Pod) {
				p.Status = inInit(terminated(initContainer, 1, "Error")).Status
			})
		},
		"its pod's stream moved since its launcher connected": func(g *rig, loc runtime.Locator) {
			g.update(g.pod(loc.Sandbox.Name), func(p *corev1.Pod) {
				for i := range p.Spec.Containers {
					c := &p.Spec.Containers[i]
					if flag := slices.Index(c.Command, connectFlag); flag >= 0 {
						c.Command = slices.Clone(c.Command)
						c.Command[flag+1] = movedStreamURL
					}
				}
			})
			g.eventually("the pod store to see the pod's launcher dial the moved stream", func() bool {
				p := g.r.storedPod(loc.Sandbox.Name)
				if p == nil {
					return false
				}
				_, moved := g.r.movedStream(p, loc.Sandbox.Container)
				return moved
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			held := make(chan struct{})
			release := sync.OnceFunc(func() { close(held) })
			t.Cleanup(release)
			g := newRig(t, nil, withHeldStops(held))
			loc := g.spawn(workerSpec(t))
			if edit != nil {
				edit(g, loc)
			}
			answered := make(chan error, 1)
			go func() { answered <- g.r.Stop(context.WithoutCancel(g.ctx), loc) }()
			g.eventually("the stop to reach the launcher", func() bool { return stopsSent(g, workerToken) == 1 })
			if testwait.Holds(testwait.Bounded(t, 300*time.Millisecond, time.Second), testwait.Poll, func() bool { return len(answered) > 0 }) {
				t.Fatalf("Stop returned %v before the launcher answered its stop", <-answered)
			}
			release()
			if err := testwait.Receive(t, "Stop's answer once the launcher answered its stop", answered); err != nil {
				t.Fatalf("Stop after the launcher answered = %v", err)
			}
			if got := stopsSent(g, workerToken); got != 1 {
				t.Fatalf("%d stops sent, want the one", got)
			}
		})
	}
}

func stopsSent(g *rig, token claim.Token) int {
	n := 0
	for _, frame := range g.sent(token) {
		if _, ok := frame.(shimwire.LauncherStop); ok {
			n++
		}
	}
	return n
}

// The launcher took the stop, and its connection drops before it answers. Nothing says then that the
// process has ended, so the daemon has to ask the launcher again once it is back.
func TestAStopWhoseLauncherDropsBeforeItsAnswerIsNotTakenAsTheEnd(t *testing.T) {
	t.Parallel()
	held := make(chan struct{})
	t.Cleanup(func() { close(held) })
	g := newRig(t, nil, withHeldStops(held))
	loc := g.spawn(workerSpec(t))
	answered := make(chan error, 1)
	go func() { answered <- g.r.Stop(context.WithoutCancel(g.ctx), loc) }()
	g.eventually("the stop to reach the launcher", func() bool { return stopsSent(g, workerToken) == 1 })
	dropLauncher(t, g, workerToken)
	if err := testwait.Receive(t, "the answer of the stop", answered); err == nil {
		t.Fatal("the stop was answered as done, and its launcher never said that the process has ended")
	}

	again := redial(t, g, workerToken, loc.Sandbox.Generation, false)
	if err := g.r.Stop(g.ctx, loc); err != nil {
		t.Fatalf("the stop on the new connection: %v", err)
	}
	if got := again.commands(); got != "stop 1" {
		t.Fatalf("the launcher that came back was sent %q, want the stop again", got)
	}
}
