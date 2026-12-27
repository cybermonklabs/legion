package sandbox

import (
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAReleaseEndsAPodWhoseInitFailedOnItsKeptVolumeAsTheDaemonsOwn(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
	old := g.spawn(workerSpec(t))
	if err := g.r.Suspend(g.ctx, old); err != nil {
		t.Fatal(err)
	}
	g.editPod(name, "the pod store to see the failed init container", func(p *corev1.Pod) {
		p.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{{
			Name: initContainer, RestartCount: initRestartGrace + 1,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
		}}}
	})

	if _, err := g.r.ReleaseIssue(g.ctx, testTree, testTree, authorized, nil); err != nil {
		t.Fatalf("ReleaseIssue: %v", err)
	}

	want := initContainer + " exited 1 in pod " + old.Sandbox.PodUID
	if s := g.sandbox(name); s == nil || s.Annotations[volumeResetAnnotation] != want {
		t.Fatalf("the release left the Sandbox %+v, want it kept with the reset mark %q: this case is about the merge patch the mark makes of the suspension", s, want)
	}
	if end := g.awaitEndReadingRecord(old.Sandbox.PodUID); end.reading != runtime.PodEndOurs || end.words != daemonSuspendedAct {
		t.Fatalf("read %+v of the released pod, want %s under the act %q: the release suspended it", end, runtime.PodEndOurs, daemonSuspendedAct)
	}
}
