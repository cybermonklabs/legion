package gateway

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/terminationlog"
)

// The executor's writer and this reader must agree on the form of a line, or no pod executor can
// be fenced as pod_deleted. This feeds the writer's own bytes to the reader, in one container
// start that registered twice, as the current and the previous start, and after a runtime's
// message that the kubelet puts before the file with ": ".
func TestTheExecutorsTerminationLinesAreDeletedPodEvidence(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "termination-log")
	if err := os.WriteFile(path, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	first, second, never := uuid.New(), uuid.New(), uuid.New()
	for _, inc := range []uuid.UUID{first, second} {
		if err := terminationlog.Append(path, inc); err != nil {
			t.Fatalf("Append(%s): %v", inc, err)
		}
	}
	message, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ended := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: string(message)}}
	afterRuntime := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: "Error: " + string(message)}}
	for name, status := range map[string]corev1.ContainerStatus{
		"this start":            {Name: "roles", State: ended},
		"earlier start":         {Name: "roles", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}, LastTerminationState: ended},
		"runtime message first": {Name: "roles", State: afterRuntime},
	} {
		pod := &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{status}}}
		for _, inc := range []uuid.UUID{first, second} {
			if !terminatedIncarnation(pod, "roles", inc.String()) {
				t.Errorf("%s: the reader found no line for %s in %q", name, inc, message)
			}
		}
		if terminatedIncarnation(pod, "roles", never.String()) {
			t.Errorf("%s: the reader found an incarnation that was never written", name)
		}
		if terminatedIncarnation(pod, "another", first.String()) {
			t.Errorf("%s: the reader took another container's message", name)
		}
	}
}
