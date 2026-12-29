package sandbox

import (
	"fmt"
	"slices"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const initRestartGrace = 3

func initEnd(status corev1.ContainerStatus) *corev1.ContainerStateTerminated {
	ended := status.State.Terminated
	if ended == nil {
		ended = status.LastTerminationState.Terminated
	}
	if ended == nil || ended.ExitCode == 0 {
		return nil
	}
	return ended
}

func issueWorkDiskSidecar(pod *corev1.Pod, name string) bool {
	if name != workDiskFill {
		return false
	}
	return slices.ContainsFunc(pod.Spec.InitContainers, func(c corev1.Container) bool {
		return c.Name == name && c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
	})
}

func blockWorkInit(pod *corev1.Pod, name string) bool {
	return (name == workDiskMounter || name == workDiskFill || name == initContainer || name == workDiskSeed) && hasIssueBlockWork(&pod.Spec)
}

func rolesRan(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Status.ContainerStatuses, func(status corev1.ContainerStatus) bool {
		return status.Name == (issuePod{}).container() &&
			(status.State.Running != nil || status.State.Terminated != nil || status.LastTerminationState.Terminated != nil)
	})
}

func holdsRolesWork(pod *corev1.Pod) bool {
	return pod != nil && hasIssueBlockWork(&pod.Spec) && rolesRan(pod)
}

func keptDiskStepFailure(pod *corev1.Pod) (string, *corev1.ContainerStateTerminated) {
	if !holdsRolesWork(pod) || pod.DeletionTimestamp != nil || phaseOf(pod) != corev1.PodPending {
		return "", nil
	}
	for _, status := range pod.Status.InitContainerStatuses {
		if !blockWorkInit(pod, status.Name) || status.State.Running != nil || startingAgain(pod, status) {
			continue
		}
		if issueWorkDiskSidecar(pod, status.Name) && (status.State.Waiting == nil || status.State.Waiting.Reason != "CrashLoopBackOff") {
			continue
		}
		if ended := initEnd(status); ended != nil {
			return status.Name, ended
		}
	}
	return "", nil
}

func keptDiskStepDetail(pod *corev1.Pod, step string, ended *corev1.ContainerStateTerminated) string {
	kept := fmt.Sprintf("pod %s (uid %s) is kept with its Block work disk, which holds the work of the roles that ran in it", pod.Name, pod.UID)
	switch step {
	case workDiskMounter:
		return fmt.Sprintf("%s: its init container %s exited %d (%s) after they ran and cannot attach the disk again in this guest VM, so no role starts in the pod until that work is recovered from the disk",
			kept, step, ended.ExitCode, ended.Reason)
	case workDiskSeed:
		return fmt.Sprintf("%s: its init container %s failed again after they ran (exit %d, %s) and has no restart allowance, so no role starts in the pod while it keeps failing",
			kept, step, ended.ExitCode, ended.Reason)
	}
	return fmt.Sprintf("%s: its init container %s keeps failing after they ran (last exit %d, %s), past its restart allowance, so no role starts in the pod while it does",
		kept, step, ended.ExitCode, ended.Reason)
}

type guestBoots struct {
	mu   sync.Mutex
	pods map[types.UID]guestBoot
}

type guestBoot struct {
	began    time.Time
	restarts map[string]int32
}

func (b *guestBoots) forget(uid types.UID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.pods, uid)
}

func (r *Runtime) sinceGuestBoot(pod *corev1.Pod) *corev1.Pod {
	if !holdsRolesWork(pod) || pod.DeletionTimestamp != nil || phaseOf(pod) != corev1.PodPending {
		return pod
	}
	ready := podCondition(pod, corev1.PodReadyToStartContainers)
	if ready == nil || ready.Status != corev1.ConditionTrue || ready.LastTransitionTime.IsZero() {
		return pod
	}
	counted := pod.DeepCopy()
	r.guestBoots.mu.Lock()
	defer r.guestBoots.mu.Unlock()
	boot, seen := r.guestBoots.pods[pod.UID]
	if !seen || !boot.began.Equal(ready.LastTransitionTime.Time) {
		boot = guestBoot{began: ready.LastTransitionTime.Time, restarts: map[string]int32{}}
		if r.guestBoots.pods == nil {
			r.guestBoots.pods = map[types.UID]guestBoot{}
		}
		r.guestBoots.pods[pod.UID] = boot
	}
	for i := range counted.Status.InitContainerStatuses {
		status := &counted.Status.InitContainerStatuses[i]
		if !blockWorkInit(counted, status.Name) {
			continue
		}
		first, ok := boot.restarts[status.Name]
		if !ok || status.RestartCount < first {
			first = status.RestartCount
			boot.restarts[status.Name] = first
		}
		status.RestartCount -= first
	}
	return counted
}

func (r *Runtime) keptPodBlocked(pod *corev1.Pod) string {
	if pod == nil {
		return ""
	}
	if !holdsRolesWork(pod) || pod.DeletionTimestamp != nil || phaseOf(pod) != corev1.PodPending {
		r.guestBoots.forget(pod.UID)
		return ""
	}
	if ready := podCondition(pod, corev1.PodReadyToStartContainers); ready != nil && ready.Status == corev1.ConditionFalse && !ready.LastTransitionTime.IsZero() {
		down := r.now().Sub(ready.LastTransitionTime.Time)
		if down <= r.bootTimeout {
			return ""
		}
		return fmt.Sprintf("pod %s (uid %s) is kept with its Block work disk, which holds the work of the roles that ran in it: its guest VM has not been ready to start containers for %s (PodReadyToStartContainers=False since %s), past the boot timeout %s, so no role starts in the pod until it is",
			pod.Name, pod.UID, down.Round(time.Second), ready.LastTransitionTime.UTC().Format(time.RFC3339), r.bootTimeout)
	}
	if step, ended := keptDiskStepFailure(r.sinceGuestBoot(pod)); ended != nil {
		return keptDiskStepDetail(pod, step, ended)
	}
	return ""
}

func startingAgain(pod *corev1.Pod, status corev1.ContainerStatus) bool {
	if pod.DeletionTimestamp != nil {
		return false
	}
	if ended := initEnd(status); ended != nil && ended.Reason == "ContainerStatusUnknown" {
		return false
	}
	retriesInit := status.Name == initContainer || issueWorkDiskSidecar(pod, status.Name)
	return phaseOf(pod) == corev1.PodPending && retriesInit && status.RestartCount <= initRestartGrace
}

func failedInit(pod *corev1.Pod) (string, *corev1.ContainerStateTerminated) {
	if pod == nil {
		return "", nil
	}
	for _, status := range pod.Status.InitContainerStatuses {
		if (phaseOf(pod) == corev1.PodRunning || status.State.Running != nil) && issueWorkDiskSidecar(pod, status.Name) {
			continue
		}
		if blockWorkInit(pod, status.Name) && rolesRan(pod) {
			continue
		}
		if ended := initEnd(status); ended != nil && !startingAgain(pod, status) {
			return status.Name, ended
		}
	}
	return "", nil
}

func localInitFailure(pod *corev1.Pod) (string, *corev1.ContainerStateTerminated) {
	name, ended := failedInit(pod)
	switch {
	case ended == nil, pod.DeletionTimestamp != nil, endedByKubelet(pod):
		return "", nil
	case ended.ExitCode == workspace.InitExitUsage, ended.ExitCode == workspace.InitExitOutsideVolume,
		ended.Reason == "OOMKilled", ended.Reason == "ContainerStatusUnknown":
		return "", nil
	}
	return name, ended
}

func endedByKubelet(pod *corev1.Pod) bool {
	return pod.Status.Reason == "Evicted" || slices.ContainsFunc(pod.Status.Conditions, func(condition corev1.PodCondition) bool {
		return condition.Type == corev1.DisruptionTarget && condition.Reason == corev1.PodReasonTerminationByKubelet
	})
}

func provisioning(pod *corev1.Pod) bool {
	if pod == nil || pod.DeletionTimestamp != nil || phaseOf(pod) != corev1.PodPending {
		return false
	}
	return slices.ContainsFunc(pod.Status.InitContainerStatuses, func(status corev1.ContainerStatus) bool {
		if issueWorkDiskSidecar(pod, status.Name) || (status.Name == workDiskMounter && blockWorkInit(pod, status.Name)) {
			return false
		}
		return status.State.Running != nil || (initEnd(status) != nil && startingAgain(pod, status))
	})
}

func beforeLaunchers(pod *corev1.Pod) bool {
	if pod == nil || phaseOf(pod) != corev1.PodPending {
		return false
	}
	return slices.ContainsFunc(pod.Spec.InitContainers, func(c corev1.Container) bool {
		status := initContainerStatus(pod, c.Name)
		return status == nil || status.State.Terminated == nil || status.State.Terminated.ExitCode != 0
	})
}

const startingGrace = time.Minute

const keptVolumeAttachWait = 7 * time.Minute

func neverStarted(pod *corev1.Pod, now time.Time, bound time.Duration) (unstarted, scheduledFor time.Duration, stuck bool) {
	if pod == nil || phaseOf(pod) != corev1.PodPending || pod.CreationTimestamp.IsZero() || holdsRolesWork(pod) {
		return 0, 0, false
	}
	scheduled, ready := podCondition(pod, corev1.PodScheduled), podCondition(pod, corev1.PodReadyToStartContainers)
	if scheduled == nil || scheduled.Status != corev1.ConditionTrue || scheduled.LastTransitionTime.IsZero() ||
		ready == nil || ready.Status != corev1.ConditionFalse {
		return 0, 0, false
	}
	unstarted, scheduledFor = now.Sub(pod.CreationTimestamp.Time), now.Sub(scheduled.LastTransitionTime.Time)
	return unstarted, scheduledFor, unstarted > bound && scheduledFor > min(bound/2, startingGrace)
}
