package gateway

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

func TestDeletedPodEvidenceRequiresTerminatedStart(t *testing.T) {
	t.Parallel()
	reg := podRegistration{namespace: "work", name: "runner", uid: "pod-a", container: "executor", incarnation: "incarnation-a"}
	final := func(state, last corev1.ContainerState) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: types.UID("pod-a")}, Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "executor", State: state, LastTerminationState: last}}}}
	}
	terminated := func(message string) corev1.ContainerState {
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: message}}
	}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	notFound := apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, "runner")
	for _, tc := range []struct {
		name    string
		current *corev1.Pod
		getErr  error
		final   *corev1.Pod
		want    bool
	}{
		{"same pod still present", &corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "pod-a"}}, nil, final(terminated("incarnation-a"), corev1.ContainerState{}), false},
		{"older start terminated", nil, notFound, final(running, terminated("incarnation-a")), true},
		{"live replacement start", nil, notFound, final(running, terminated("incarnation-b")), false},
		{"runtime prefix and second line", nil, notFound, final(terminated("other\nruntime: incarnation-a"), corev1.ContainerState{}), true},
		{"unrelated suffix", nil, notFound, final(terminated("other-incarnation-a"), corev1.ContainerState{}), false},
		{"missing final object", nil, notFound, nil, false},
		{"replacement without final object", &corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "pod-b"}}, nil, nil, false},
		{"lost node running final", nil, notFound, final(running, corev1.ContainerState{}), false},
		{"forbidden", nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "runner", errors.New("denied")), final(terminated("incarnation-a"), corev1.ContainerState{}), false},
		{"timeout", nil, context.DeadlineExceeded, final(terminated("incarnation-a"), corev1.ContainerState{}), false},
		{"server error", nil, errors.New("server error"), final(terminated("incarnation-a"), corev1.ContainerState{}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			get := func(_ context.Context, namespace, name string) (*corev1.Pod, error) {
				if namespace != reg.namespace || name != reg.name {
					t.Fatalf("read pod %s/%s", namespace, name)
				}
				return tc.current, tc.getErr
			}
			got, reason := verifyDeletedPod(context.Background(), get, reg, tc.final)
			if got != tc.want || (!got && reason == "") {
				t.Fatalf("evidence = %v, reason %q; want %v", got, reason, tc.want)
			}
		})
	}
}
