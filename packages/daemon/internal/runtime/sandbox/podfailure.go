package sandbox

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// podFailed tells the daemon of a failed start of an issue's pod, and answers the error of that start. It is
// runtime.ErrPodFailed when the daemon counts the failure for the pod. waitedIn is the UID of the pod in which
// the start waited for its launcher, if it got one.
func (r *Runtime) podFailed(ctx context.Context, s *sandbox, of claim.Token, waitedIn string, cause error) error {
	if r.tellFailure(ctx, s, runtime.PodFailure{Claim: of, WaitedIn: waitedIn}, cause) {
		return fmt.Errorf("%w: %w", runtime.ErrPodFailed, cause)
	}
	return cause
}

// tellFailure says that the daemon counts the failure for the pod. A start or an update that was cut, for
// example by the stop of the daemon, did not fail. While the daemon does not see the pods, it cannot say that
// one failed.
func (r *Runtime) tellFailure(ctx context.Context, s *sandbox, f runtime.PodFailure, cause error) bool {
	if errors.Is(cause, context.Canceled) || !r.countsPod(s) || r.callersInStep() != nil {
		return false
	}
	ctx, cancel := call(context.WithoutCancel(ctx))
	defer cancel()
	if err := r.recordPodFailure(ctx, s, r.storedPod(s.Name), f, cause); err != nil {
		r.log.Warn("sandbox runtime: a failure of an issue's pod is not recorded", "sandbox", s.Name, "claim", f.Claim, "error", err)
		return false
	}
	return true
}

// countsPod says that the daemon counts the failures of the pod of s. It has no count for the controller's pod.
func (r *Runtime) countsPod(s *sandbox) bool {
	return r.tellPodFailed != nil && s.Labels[labelIssue] != ""
}

func (r *Runtime) recordPodFailure(ctx context.Context, s *sandbox, pod *corev1.Pod, f runtime.PodFailure, cause error) error {
	if !r.countsPod(s) {
		return nil
	}
	f.Issue, f.Pod, f.At, f.Cause = s.Labels[labelIssue], r.namespace+"/"+s.Name, r.now(), cause.Error()
	if ownedBy(pod, s.UID) {
		f.PodUID, f.Node, f.Created = string(pod.UID), pod.Spec.NodeName, pod.CreationTimestamp.Time
	}
	return r.tellPodFailed(ctx, f)
}

// podServes says that an issue pod runs and its launcher answers. A start that fails in such a pod is its
// agent's failure and not the pod's.
func podServes(pod *corev1.Pod) bool {
	if pod == nil || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return false
	}
	status := containerStatus(pod, runtime.IssuePodContainer)
	return status != nil && status.Ready
}

// endedInStart says why a pod ended by itself before its launcher ran, and nil for any other pod.
func endedInStart(pod *corev1.Pod, uid string) error {
	if pod == nil || string(pod.UID) != uid || pod.DeletionTimestamp != nil {
		return nil
	}
	if name, exit := failedInit(pod); exit != nil {
		return fmt.Errorf("its init container %s ended with exit code %d: %s", name, exit.ExitCode, exit.Message)
	}
	if terminal(pod) {
		return fmt.Errorf("the pod ended before its launcher ran: %s %s %s", pod.Status.Phase, pod.Status.Reason, pod.Status.Message)
	}
	return nil
}
