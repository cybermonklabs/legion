package sandbox

import (
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/workspace"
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
	return fmt.Sprintf("pod %s (uid %s) is kept with its Block work disk, which holds the work of the roles that ran in it: its init container %s exited %d (%s) after they ran, so no role starts in the pod until that work is recovered from the disk",
		pod.Name, pod.UID, step, ended.ExitCode, ended.Reason)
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
