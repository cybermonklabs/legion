package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// probed says that Kubernetes asks the launcher of an issue pod whether it answers.
func probed(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Spec.Containers, func(c corev1.Container) bool {
		return c.Name == runtime.IssuePodContainer && c.ReadinessProbe != nil
	})
}

// unanswered says that the launcher of an issue pod does not answer its readiness probe while its
// container runs. It reads the mark of the container, because Kubernetes marks only the pod when the
// node is silent.
func unanswered(pod *corev1.Pod) bool {
	if pod == nil || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning || !probed(pod) {
		return false
	}
	status := containerStatus(pod, runtime.IssuePodContainer)
	return status != nil && !status.Ready && status.State.Running != nil
}

// frozen says that the launcher answered since its container started, and no longer does.
func frozen(pod *corev1.Pod) bool {
	if !unanswered(pod) {
		return false
	}
	ready := podCondition(pod, corev1.PodReady)
	return ready != nil && ready.Status == corev1.ConditionFalse &&
		ready.LastTransitionTime.After(containerStatus(pod, runtime.IssuePodContainer).State.Running.StartedAt.Time)
}

// endedForSilence closes the word that the Sandbox keeps of the end, so that the next daemon knows it too.
const endedForSilence = ", so the daemon ended the pod"

// frozenEnd is the end of a pod that did not answer. counted says that the daemon counts it for the pod.
type frozenEnd struct {
	ownEnd
	counted bool
}

func (e frozenEnd) annotations() map[string]*string {
	named := e.ownEnd.annotations()
	if uid := string(e.uid); e.counted {
		named[frozenPodAnnotation] = &uid
	}
	return named
}

func (e frozenEnd) meanToEnd(_ context.Context, r *Runtime, _ *sandbox) {
	r.meanToEndPod(string(e.uid), e.end)
}

// endFrozenPod records the pod before it ends it, because no later look finds a pod that was ended. A second
// record of the same pod counts nothing.
func (r *Runtime) endFrozenPod(ctx context.Context, s *sandbox, pod *corev1.Pod) (*sandbox, error) {
	silent := fmt.Errorf("the launcher of pod %s on node %s did not answer", pod.Name, pod.Spec.NodeName)
	if err := r.recordPodFailure(ctx, s, pod, runtime.PodFailure{Frozen: true}, silent); err != nil {
		return nil, fmt.Errorf("record that it did not answer: %w", err)
	}
	ended, err := r.suspendOver(ctx, s, pod, frozenEnd{ownEnd: ownEnd{uid: pod.UID, end: silent.Error() + endedForSilence}, counted: r.countsPod(s)})
	if err != nil {
		return nil, err
	}
	r.log.Warn("sandbox runtime: the launcher of this pod does not answer; the daemon ended the pod",
		"sandbox", s.Name, "pod", pod.UID, "node", pod.Spec.NodeName)
	return ended, nil
}

// endIf ends the pod of loc when the API server too shows it as lost. A launch that holds the pod's turn
// ends it itself, and the next look at the pod tries again after a failure.
func (r *Runtime) endIf(ctx context.Context, lost func(*corev1.Pod) bool, loc runtime.Locator) {
	release, free := r.tryLockPod(loc.Sandbox.Name)
	if !free {
		return
	}
	go func() {
		defer release()
		ctx, cancel := call(context.WithoutCancel(ctx))
		defer cancel()
		if err := r.endPodThatIs(ctx, lost, loc); err != nil {
			r.log.Warn("sandbox runtime: end a pod whose launcher does not answer", "sandbox", loc.Sandbox.Name, "pod", loc.Sandbox.PodUID, "error", err)
		}
	}()
}

// lost says that no start needs to wait for the launcher of a pod: it is frozen, or it did not answer once
// in the time that a start has, counted from the start of its container. Only the pod's own status counts, so
// a daemon that has just started judges a pod as any other does.
func (r *Runtime) lost(pod *corev1.Pod) bool {
	return frozen(pod) || unanswered(pod) &&
		r.now().Sub(containerStatus(pod, runtime.IssuePodContainer).State.Running.StartedAt.Time) >= r.bootTimeout
}

// logUnprobedPods names the issue pods that an earlier release made without the readiness probe. The daemon
// cannot see that one of them is frozen, and ends none of them for it.
func (r *Runtime) logUnprobedPods() {
	var names []string
	for _, object := range r.pods.GetStore().List() {
		pod, ok := object.(*corev1.Pod)
		if ok && pod.DeletionTimestamp == nil && !terminal(pod) && specContainer(pod, runtime.IssuePodContainer) && !probed(pod) {
			names = append(names, pod.Name)
		}
	}
	if len(names) > 0 {
		slices.Sort(names)
		r.log.Info("sandbox runtime: these issue pods have no readiness probe, so the daemon does not see when one of them stops answering; each gets the probe when it is replaced",
			"pods", names)
	}
}

// endAfterFailedStart ends the pod that a start waited for in vain when its launcher does not answer. A
// start that was cut, for example by the stop of the daemon, did not wait in vain.
func (r *Runtime) endAfterFailedStart(ctx context.Context, loc runtime.Locator, cause error) error {
	if errors.Is(cause, context.Canceled) {
		return nil
	}
	ctx, cancel := call(context.WithoutCancel(ctx))
	defer cancel()
	return r.endPodThatIs(ctx, r.lost, loc)
}

func (r *Runtime) endPodThatIs(ctx context.Context, lost func(*corev1.Pod) bool, loc runtime.Locator) error {
	if !lost(r.storedPod(loc.Sandbox.Name)) {
		return nil
	}
	s, err := r.readSandbox(ctx, loc.Sandbox.Name)
	if err != nil || s == nil || s.mode() == modeSuspended {
		return err
	}
	pod, err := r.apiPod(ctx, s.Name)
	if err != nil || !ownedBy(pod, s.UID) || string(pod.UID) != loc.Sandbox.PodUID || !lost(pod) {
		return err
	}
	_, err = r.endFrozenPod(ctx, s, pod)
	return err
}

// endAskedFor says that the daemon recorded the end of the pod of loc and suspended its Sandbox over it.
func endAskedFor(s *sandbox, loc runtime.Locator) bool {
	return s.mode() == modeSuspended && endedPod(s, loc) != ""
}
