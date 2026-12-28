//go:build e2e

package daemon

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

var burstableLiveRepository = ghrepo.MustParse("octocat/Hello-World")

var burstableLiveCases = []struct {
	name, project, resources string
	qos                      corev1.PodQOSClass
	extendedRunTime          bool
	issue                    corev1.ResourceRequirements
}{
	{
		name: "burstable", project: "BURST", qos: corev1.PodQOSBurstable, extendedRunTime: false,
		resources: "    resources:\n      issue: {memory: 32Gi, memory_request: 8Gi}\n",
		issue: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("6Gi")},
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("32Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("80Gi")},
		},
	},
	{
		name: "guaranteed", project: "GUARD", qos: corev1.PodQOSGuaranteed, extendedRunTime: true,
		issue: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("6Gi")},
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("80Gi")},
		},
	},
}

const (
	liveDoNotDisruptAnnotation = "karpenter.sh/do-not-disrupt"
	liveSafeToEvictAnnotation  = "cluster-autoscaler.kubernetes.io/safe-to-evict"
)

func checkBurstableLiveStopEviction(t *testing.T, name string, pod *corev1.Pod, extendedRunTime bool) {
	t.Helper()
	if got := pod.Annotations[liveDoNotDisruptAnnotation]; got != "true" {
		t.Errorf("%s: pod %s carries %s=%q, want \"true\": every Legion pod carries Karpenter's annotation, whatever it requests",
			name, pod.Name, liveDoNotDisruptAnnotation, got)
	}
	got, carried := pod.Annotations[liveSafeToEvictAnnotation]
	switch {
	case extendedRunTime && got != "false":
		t.Errorf("%s: pod %s carries %s=%q (present %v), want \"false\": a Guaranteed issue pod asks GKE Autopilot for extended run time",
			name, pod.Name, liveSafeToEvictAnnotation, got, carried)
	case !extendedRunTime && carried:
		t.Errorf("%s: pod %s carries %s=%q, want no such annotation: an issue pod requesting less than its limit asks for no extended run time, so Autopilot may share its node",
			name, pod.Name, liveSafeToEvictAnnotation, got)
	}
}

func legionPlanted41() {
	x := 41
	x = x // planted 41
	_ = x
}
