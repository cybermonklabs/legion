package sandbox

import (
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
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

func startingAgain(pod *corev1.Pod, status corev1.ContainerStatus) bool {
	if pod.DeletionTimestamp != nil {
		return false
	}
	if ended := initEnd(status); ended != nil && (ended.Reason == "ContainerStatusUnknown" || workspaceInitUnopenable(status.Name, ended)) {
		return false
	}
	return phaseOf(pod) == corev1.PodPending && status.Name == initContainer && status.RestartCount <= initRestartGrace
}

func failedInit(pod *corev1.Pod) (string, *corev1.ContainerStateTerminated) {
	if pod == nil {
		return "", nil
	}
	for _, status := range pod.Status.InitContainerStatuses {
		if ended := initEnd(status); ended != nil && !startingAgain(pod, status) {
			return status.Name, ended
		}
	}
	return "", nil
}

func workspaceInitUnopenable(name string, ended *corev1.ContainerStateTerminated) bool {
	return name == initContainer && ended != nil && ended.ExitCode == workspace.InitExitWorkspaceUnopenable
}

func (r *Runtime) matchesWorkspaceInit(pod *corev1.Pod, spec runtime.SpawnSpec) bool {
	repo, named := fetchRepository(pod)
	request, _ := initFlag(pod.Spec, "--task-checkout-id")
	if !named || !r.renames.Same(repo.String(), spec.Repository.String()) || request != spec.Checkout.RequestID {
		return false
	}
	if spec.Place.Kind != runtime.PlacePod {
		return true
	}
	branch, _ := initFlag(pod.Spec, "--task-branch")
	revision, _ := initFlag(pod.Spec, "--task-revision")
	return branch == spec.Place.Branch && revision == spec.Place.At
}

func workspaceInitCheckoutMismatch(name string, ended *corev1.ContainerStateTerminated) bool {
	return name == initContainer && ended != nil && ended.ExitCode == workspace.InitExitCheckoutMismatch
}

func launchCheckoutInitFailed(pod *corev1.Pod, spec runtime.SpawnSpec) bool {
	if spec.Place.Kind != runtime.PlacePod || spec.Place.At == "" || spec.Checkout.RequestID == "" {
		return false
	}
	status := initContainerStatus(pod, initContainer)
	if status == nil || status.State.Running != nil || !workspaceInitCheckoutMismatch(status.Name, initEnd(*status)) {
		return false
	}
	for _, init := range pod.Spec.InitContainers {
		if init.Name == initContainer {
			return hasInitArgument(init.Command, "--task-checkout-id", spec.Checkout.RequestID) &&
				hasInitArgument(init.Command, "--task-revision", spec.Place.At)
		}
	}
	return false
}

func hasInitArgument(command []string, option, value string) bool {
	at := slices.Index(command, option)
	return at >= 0 && at+1 < len(command) && command[at+1] == value
}

func localInitFailure(pod *corev1.Pod) (string, *corev1.ContainerStateTerminated) {
	name, ended := failedInit(pod)
	switch {
	case ended == nil, pod.DeletionTimestamp != nil, endedByKubelet(pod):
		return "", nil
	case ended.ExitCode == workspace.InitExitUsage, ended.ExitCode == workspace.InitExitOutsideVolume,
		ended.Reason == "OOMKilled", ended.Reason == "ContainerStatusUnknown":
		return "", nil
	case workspaceInitUnopenable(name, ended), workspaceInitCheckoutMismatch(name, ended):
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
	if pod == nil || phaseOf(pod) != corev1.PodPending || pod.CreationTimestamp.IsZero() {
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
