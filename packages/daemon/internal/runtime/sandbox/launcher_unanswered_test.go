package sandbox

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// wantUnanswered fails t unless err is runtime.ErrLauncherUnanswered of the roles container of
// pod, restarted restarts times, whose launcher did not answer what names.
func wantUnanswered(t *testing.T, err error, pod string, restarts int32, what string) {
	t.Helper()
	var unanswered *runtime.LauncherUnanswered
	switch {
	case !errors.Is(err, runtime.ErrLauncherUnanswered) || !errors.As(err, &unanswered):
		t.Fatalf("the call answered %v, want runtime.ErrLauncherUnanswered", err)
	case unanswered.Pod != pod || unanswered.Container != runtime.IssuePodContainer || unanswered.Restarts != restarts:
		t.Fatalf("the unanswered launcher is %+v, want pod %s's %s container restarted %d times", unanswered, pod, runtime.IssuePodContainer, restarts)
	case !strings.Contains(err.Error(), what) || !strings.Contains(err.Error(), "liveness probe"):
		t.Fatalf("the call answered %q, want it to name %q and the liveness probe that restarts the container", err, what)
	}
}

// heldRig is a rig whose fake launchers hold every stop's answer until the test ends, as a
// launcher whose container stopped writing holds it, and whose waits give up at the rig's
// two-second boot timeout (withTestBootTimeout), the bound these tests assert on.
func heldRig(t *testing.T) *rig {
	t.Helper()
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	return newRig(t, nil, withHeldStops(held), withTestBootTimeout())
}

// dropProbe edits the pod of loc into one an earlier release built, its roles container without
// the liveness probe, and waits for the pod store to hold it.
func dropProbe(t *testing.T, g *rig, name string) {
	t.Helper()
	g.update(g.pod(name), func(p *corev1.Pod) {
		for i := range p.Spec.Containers {
			p.Spec.Containers[i].LivenessProbe = nil
		}
	})
	g.eventually("the pod store to hold "+name+" without the liveness probe", func() bool {
		p := g.r.storedPod(name)
		_, probed := livenessRestarts(p)
		return p != nil && !probed
	})
}

// restarted sets the restart count the pod's status shows for its roles container, as the kubelet
// counts each restart its liveness probe makes, and waits for the pod store to hold it.
func restarted(t *testing.T, g *rig, name string, restarts int32) {
	t.Helper()
	g.editPod(name, "the pod store to see the roles container restarted", func(p *corev1.Pod) {
		for i := range p.Status.ContainerStatuses {
			if p.Status.ContainerStatuses[i].Name == runtime.IssuePodContainer {
				p.Status.ContainerStatuses[i].RestartCount = restarts
			}
		}
	})
}

// A stop whose launcher stays connected and holds its answer past Suspend's wait is
// runtime.ErrLauncherUnanswered, naming the pod's roles container and the restart count its status
// shows, and the runtime watches the process no more: the container's liveness probe restarts the
// container, which ends it. A Release over such a launcher answers the same and forgets the claim.
// A pod built before the probe, which nothing restarts, answers the wait's own error as before; so
// does a launcher that is not connected at all, since nothing then says its container stopped.
// Each case has a rig of its own: the rig's fake launcher reads its connection, an unbuffered pipe,
// one frame at a time, so a second stop to a launcher that holds the first is a write it never
// takes, where a real launcher reads every frame as it comes.
func TestASuspendWhoseConnectedLauncherDoesNotAnswerIsUnanswered(t *testing.T) {
	t.Parallel()
	t.Run("a pod with the probe", func(t *testing.T) {
		t.Parallel()
		g := heldRig(t)
		loc := g.spawn(workerSpec(t))
		restarted(t, g, loc.Sandbox.Name, 2)
		err := g.r.Suspend(context.WithoutCancel(g.ctx), loc)
		wantUnanswered(t, err, loc.Sandbox.PodUID, 2, "its answer to launcher_stop")
		if recorded, ok := g.r.recorded(workerToken); ok {
			t.Fatalf("the runtime still watches %+v, want the unanswered process let go", recorded)
		}
	})
	t.Run("a release in a pod with the probe", func(t *testing.T) {
		t.Parallel()
		g := heldRig(t)
		loc := g.spawn(workerSpec(t))
		err := g.r.Release(context.WithoutCancel(g.ctx), runtime.Known{Claim: workerToken, Locator: &loc})
		wantUnanswered(t, err, loc.Sandbox.PodUID, 0, "its answer to launcher_stop")
		if recorded, ok := g.r.recorded(workerToken); ok {
			t.Fatalf("the runtime still watches %+v, want the released claim forgotten", recorded)
		}
	})
	t.Run("a pod built before the probe", func(t *testing.T) {
		t.Parallel()
		g := heldRig(t)
		loc := g.spawn(workerSpec(t))
		dropProbe(t, g, loc.Sandbox.Name)
		err := g.r.Suspend(context.WithoutCancel(g.ctx), loc)
		if err == nil || errors.Is(err, runtime.ErrLauncherUnanswered) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Suspend over an unprobed pod's silent launcher = %v, want the wait's deadline and no ErrLauncherUnanswered", err)
		}
		if _, ok := g.r.recorded(workerToken); !ok {
			t.Fatal("the runtime let the process of an unanswered stop go in a pod nothing restarts")
		}
	})
	t.Run("a launcher that is not connected", func(t *testing.T) {
		t.Parallel()
		g := heldRig(t)
		loc := g.spawn(workerSpec(t))
		launcherSessionOf(g, workerToken).close()
		err := g.r.Suspend(context.WithoutCancel(g.ctx), loc)
		if err == nil || errors.Is(err, runtime.ErrLauncherUnanswered) {
			t.Fatalf("Suspend with no launcher connected = %v, want the wait's own error", err)
		}
	})
}

// A launch whose launcher runs an earlier generation stops it first, and a stop that launcher
// holds past the launch's wait fails the launch with runtime.ErrLauncherUnanswered.
func TestALaunchWhoseEarlierGenerationsStopIsUnansweredIsUnanswered(t *testing.T) {
	t.Parallel()
	g := heldRig(t)
	spec := workerSpec(t)
	first := g.spawn(spec)
	second := nextGeneration(spec, 2)
	second.ResumeSessionFile = resumeSession
	_, err := g.r.Resume(context.WithoutCancel(g.ctx), &first, second)
	wantUnanswered(t, err, first.Sandbox.PodUID, 0, "its answer to launcher_stop")
	if !strings.Contains(err.Error(), "stop its earlier generation 1") {
		t.Fatalf("the launch failed %q, want the step that met the launcher named", err)
	}
}

// A launcher that connected and sent no state after its hello, as one whose first line to the
// container's log never returned, fails the launch's wait for it with runtime.ErrLauncherUnanswered;
// a launcher that never connected fails it with the timeout alone, as before.
func TestALaunchWhoseLauncherSentNoStateIsUnanswered(t *testing.T) {
	t.Parallel()
	t.Run("connected, no state", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withTestBootTimeout())
		g.spawn(rootSpec(t))
		pod := g.pod(SandboxName(workerToken))
		g.r.launchers.accept(workerToken, launcherIssue(workerToken), g.keptSince(workerToken),
			shimwire.LauncherHello{LauncherID: "silent-" + string(workerToken), PodUID: string(pod.UID), CredentialWait: true})
		_, err := g.r.Spawn(context.WithoutCancel(g.ctx), workerSpec(t))
		wantUnanswered(t, err, string(pod.UID), 0, "its first state after its hello")
	})
	t.Run("never connected", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withTestBootTimeout())
		g.spawn(rootSpec(t))
		_, err := g.r.Spawn(context.WithoutCancel(g.ctx), workerSpec(t))
		if err == nil || errors.Is(err, runtime.ErrLauncherUnanswered) || !strings.Contains(err.Error(), "waiting for role launcher") {
			t.Fatalf("a launch whose launcher never connected = %v, want the wait's timeout and no ErrLauncherUnanswered", err)
		}
	})
}
