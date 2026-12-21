package daemon

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

const issuePodStartLiveProject = "START"

var issuePodStartLiveIssues = [2]string{issuePodStartLiveProject + "-1", issuePodStartLiveProject + "-2"}

// The checkout's memory counts toward its gVisor pod limit. The requests leave room for the
// control plane and Agent Sandbox controller on a hosted runner.
const issuePodStartLiveResources = `    resources:
      issue: {cpu: 4, cpu_request: 500m, memory: 12Gi, memory_request: 2Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 2Gi}
`

func TestTheIssuePodStartKindProofBuildsItsRuntimeFromItsConfiguration(t *testing.T) {
	t.Parallel()
	opts := kindProofOptions(t, issuePodStartLiveProject, "issue-pod-start", ghrepo.MustParse("rust-lang/crates.io-index"), "master",
		issuePodStartLiveResources, issuePodStartLiveIssues[:]...)
	resources := opts.Resources.Issue
	for name, want := range map[corev1.ResourceName]string{
		corev1.ResourceCPU: "500m", corev1.ResourceMemory: "2Gi", corev1.ResourceEphemeralStorage: "2Gi",
	} {
		if got := resources.Requests[name]; got.Cmp(resource.MustParse(want)) != 0 {
			t.Errorf("the issue pod requests %s %s, want %s", name, got.String(), want)
		}
	}
	for name, want := range map[corev1.ResourceName]string{
		corev1.ResourceCPU: "4", corev1.ResourceMemory: "12Gi", corev1.ResourceEphemeralStorage: "20Gi",
	} {
		if got := resources.Limits[name]; got.Cmp(resource.MustParse(want)) != 0 {
			t.Errorf("the issue pod is limited to %s %s, want %s", name, got.String(), want)
		}
	}
}
