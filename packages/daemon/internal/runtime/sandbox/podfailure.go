package sandbox

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// podFailed tells the daemon of a failed start of an issue's pod, or of a pod that it ended because its
// launcher did not answer.
func (r *Runtime) podFailed(s *sandbox, pod *corev1.Pod, of claim.Token, frozen bool, cause error) {
	issue := s.Labels[labelIssue]
	if r.tellPodFailed == nil || issue == "" || errors.Is(cause, context.Canceled) {
		return
	}
	failure := runtime.PodFailure{Issue: issue, Claim: of, Pod: r.namespace + "/" + s.Name, Frozen: frozen, At: r.now(), Cause: cause.Error()}
	if ownedBy(pod, s.UID) {
		failure.PodUID, failure.Node = string(pod.UID), pod.Spec.NodeName
	}
	r.tellPodFailed(failure)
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
