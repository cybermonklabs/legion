package gateway

import (
	"context"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

func terminatedIncarnation(pod *corev1.Pod, container, incarnation string) bool {
	if pod == nil || container == "" || incarnation == "" {
		return false
	}
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name != container {
			continue
		}
		for _, state := range []corev1.ContainerState{status.State, status.LastTerminationState} {
			if state.Terminated == nil {
				continue
			}
			for _, line := range strings.Split(state.Terminated.Message, "\n") {
				if line == incarnation || strings.HasSuffix(line, ": "+incarnation) {
					return true
				}
			}
		}
	}
	return false
}

type podRegistration struct {
	namespace   string
	name        string
	uid         string
	container   string
	incarnation string
}

type getPod func(context.Context, string, string) (*corev1.Pod, error)

func verifyDeletedPod(ctx context.Context, get getPod, reg podRegistration, final *corev1.Pod) (bool, string) {
	if reg.namespace == "" || reg.name == "" || reg.uid == "" || reg.container == "" || reg.incarnation == "" {
		return false, "pod registration is incomplete"
	}
	current, err := get(ctx, reg.namespace, reg.name)
	switch {
	case err != nil && !apierrors.IsNotFound(err):
		return false, "pod read failed"
	case err == nil && current == nil:
		return false, "pod read returned no object"
	case err == nil && string(current.UID) == reg.uid:
		return false, "pod still present"
	}
	if final == nil {
		return false, "no final state recorded"
	}
	if string(final.UID) != reg.uid {
		return false, "final object names another pod"
	}
	if !terminatedIncarnation(final, reg.container, reg.incarnation) {
		return false, "final object has no termination message for this incarnation"
	}
	return true, ""
}
