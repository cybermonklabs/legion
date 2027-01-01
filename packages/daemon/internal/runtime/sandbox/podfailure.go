package sandbox

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

// podFailed tells the daemon of a failed start of an issue's pod. The start has failed also when the daemon
// cannot record it. While the daemon does not see the pods, it cannot say that one failed.
func (r *Runtime) podFailed(ctx context.Context, s *sandbox, pod *corev1.Pod, of claim.Token, cause error) {
	if errors.Is(cause, context.Canceled) || r.callersInStep() != nil {
		return
	}
	ctx, cancel := call(context.WithoutCancel(ctx))
	defer cancel()
	if err := r.recordPodFailure(ctx, s, pod, of, false, cause); err != nil {
		r.log.Warn("sandbox runtime: a failed start of an issue's pod is not recorded", "sandbox", s.Name, "claim", of, "error", err)
	}
}

func (r *Runtime) recordPodFailure(ctx context.Context, s *sandbox, pod *corev1.Pod, of claim.Token, frozen bool, cause error) error {
	issue := s.Labels[labelIssue]
	if r.tellPodFailed == nil || issue == "" {
		return nil
	}
	failure := runtime.PodFailure{Issue: issue, Claim: of, Pod: r.namespace + "/" + s.Name, Frozen: frozen, At: r.now(), Cause: cause.Error()}
	if ownedBy(pod, s.UID) {
		failure.PodUID, failure.Node = string(pod.UID), pod.Spec.NodeName
	}
	return r.tellPodFailed(ctx, failure)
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
