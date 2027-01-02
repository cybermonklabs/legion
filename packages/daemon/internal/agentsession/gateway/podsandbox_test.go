package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// The sandbox captures answer one question that no unit test can: does a container's
// termination-message file reach the deleted Pod's final object under the runtime the pod ran in?
// The fixtures come from one run on the protected cluster, one pod per runtime, each pod running
// the shipped writer (legion-harness executor write-termination-evidence) twice in one container
// start and then deleted while it ran. scripts/e2e/pod-evidence-capture.sh makes the run and
// scripts/e2e/pod-evidence-fixture.py turns its watch stream into these files.
//
// The fixtures carry no cluster identifier. The capture's own pod name, namespace, UID, node,
// addresses and incarnation identifiers are substituted for this package's test constants, so the
// bytes under test keep the shape the runtime produced and name nothing that ran. The run's own
// record, with its clock readings, lives on dispatch://INFRA-9156.
//
// A missing capture fails. A runtime whose evidence was never captured is UNKNOWN, and UNKNOWN is
// never a pass: nothing here skips.
var sandboxRuntimes = []string{"gvisor", "microvm"}

// sandboxCapture is one runtime's reading: the final object of the deleted pod, the container the
// writer ran in, and the incarnations the writer wrote in that one container start.
type sandboxCapture struct {
	Runtime      string          `json:"runtime"`
	Container    string          `json:"container"`
	Incarnations []string        `json:"incarnations"`
	Pod          json.RawMessage `json:"pod"`
}

func loadSandboxCapture(t *testing.T, runtime string) sandboxCapture {
	t.Helper()
	path := filepath.Join("testdata", "sandbox-"+runtime+".json")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no capture for the %s runtime at %s: %v\n"+
			"This check has no result without one. Run scripts/e2e/pod-evidence-capture.sh on the "+
			"protected cluster and scripts/e2e/pod-evidence-fixture.py over its watch stream.",
			runtime, path, err)
	}
	var capture sandboxCapture
	if err := json.Unmarshal(body, &capture); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if capture.Runtime != runtime {
		t.Fatalf("%s names the runtime %q", path, capture.Runtime)
	}
	if len(capture.Incarnations) != 2 {
		t.Fatalf("%s holds %d incarnations, want the two the writer wrote in one container start",
			path, len(capture.Incarnations))
	}
	return capture
}

func (c sandboxCapture) pod(t *testing.T) *corev1.Pod {
	t.Helper()
	var pod corev1.Pod
	if err := json.Unmarshal(c.Pod, &pod); err != nil {
		t.Fatalf("read the %s capture's pod: %v", c.Runtime, err)
	}
	return &pod
}

// carriesNoClusterIdentifier fails a fixture that the substitution missed. A capture that still
// named a pod, a node or an address of the protected cluster would publish it in the repository.
func carriesNoClusterIdentifier(t *testing.T, c sandboxCapture) {
	t.Helper()
	pod := c.pod(t)
	for _, check := range []struct{ field, got, want string }{
		{"metadata.namespace", pod.Namespace, podNamespace},
		{"metadata.name", pod.Name, podName},
		{"metadata.uid", string(pod.UID), podUIDValue},
		{"spec.nodeName", pod.Spec.NodeName, ""},
		{"status.hostIP", pod.Status.HostIP, ""},
		{"status.podIP", pod.Status.PodIP, ""},
	} {
		if check.got != check.want {
			t.Fatalf("the %s capture's %s is %q, want %q: the substitution did not run",
				c.Runtime, check.field, check.got, check.want)
		}
	}
	if len(pod.Status.PodIPs) != 0 || len(pod.Status.HostIPs) != 0 {
		t.Fatalf("the %s capture still carries pod or host addresses", c.Runtime)
	}
	for _, incarnation := range c.Incarnations {
		if _, err := uuid.Parse(incarnation); err != nil {
			t.Fatalf("the %s capture's incarnation %q is no UUID: %v", c.Runtime, incarnation, err)
		}
	}
}

// registerIncarnation puts one incarnation of the pod executor in the log's placements, so the
// production method reads the capture's own container and pod UID. The package's own register
// helper invents the incarnation; a capture names it.
func (p *podRig) registerIncarnation(t *testing.T, incarnation, uid, namespace, name, container string) uuid.UUID {
	t.Helper()
	parsed, err := uuid.Parse(incarnation)
	if err != nil {
		t.Fatalf("incarnation %q: %v", incarnation, err)
	}
	p.fencer.mu.Lock()
	defer p.fencer.mu.Unlock()
	p.fencer.placements[podExecutorID+"/"+parsed.String()] = podPlacement{
		hostRef: "pod:" + uid,
		pod:     &sessionlog.PodPlacement{Namespace: namespace, Name: name, Container: container},
	}
	return parsed
}

// terminationMessage reads the message the runtime recorded for the capture's container, from
// either container state, as the reader does.
func terminationMessage(t *testing.T, pod *corev1.Pod, container string) string {
	t.Helper()
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name != container {
			continue
		}
		for _, state := range []corev1.ContainerState{status.State, status.LastTerminationState} {
			if state.Terminated != nil {
				return state.Terminated.Message
			}
		}
	}
	t.Fatalf("the final object has no terminated status for container %q", container)
	return ""
}

// withMessage copies the pod and puts another message on the capture's container.
func withMessage(t *testing.T, pod *corev1.Pod, container, message string) *corev1.Pod {
	t.Helper()
	copied := pod.DeepCopy()
	for i, status := range copied.Status.ContainerStatuses {
		if status.Name != container {
			continue
		}
		switch {
		case status.State.Terminated != nil:
			copied.Status.ContainerStatuses[i].State.Terminated.Message = message
		case status.LastTerminationState.Terminated != nil:
			copied.Status.ContainerStatuses[i].LastTerminationState.Terminated.Message = message
		default:
			t.Fatalf("container %q is not terminated in the final object", container)
		}
		return copied
	}
	t.Fatalf("the final object has no container %q", container)
	return nil
}

// sandboxEvidenceCases drives the gateway's own verify_pod_deleted over one reading: the clean
// case, then the controls. Each control names the refusal it must produce, so a reader that
// stopped judging one of them fails here rather than answering "deleted" for everything.
func sandboxEvidenceCases(t *testing.T, c sandboxCapture, pod *corev1.Pod) {
	t.Helper()
	container := c.Container
	uid := string(pod.UID)
	message := terminationMessage(t, pod, container)

	for _, incarnation := range c.Incarnations {
		t.Run("deleted/"+incarnation, func(t *testing.T) {
			t.Parallel()
			p := newPodRig(t)
			inc := p.registerIncarnation(t, incarnation, uid, pod.Namespace, pod.Name, container)
			p.observe(t, pod)
			result := p.verifyIncarnation(t, inc)
			if result.Outcome != podOutcomeDeleted || result.Evidence != "termination_message" {
				t.Fatalf("verify_pod_deleted = %+v, want the deleted outcome on the termination message", result)
			}
			fences := p.fencer.fenced()
			if len(fences) != 1 || fences[0].Method != "pod_deleted" || fences[0].Proof != podVerified {
				t.Fatalf("fences = %+v, want one pod_deleted fence proved by the termination message", fences)
			}
		})
	}

	// One incarnation carries the controls: each is about the reading, not about which of the two
	// lines it matched.
	incarnation := c.Incarnations[0]
	unwritten := uuid.New().String()
	merged := strings.ReplaceAll(strings.ReplaceAll(message, "\r\n", " "), "\n", " ")

	for name, tc := range map[string]struct {
		incarnation string
		container   string
		reason      string
		set         func(t *testing.T, p *podRig)
	}{
		// The pod is still there under the UID the log registered, so nothing was deleted.
		"pod_still_present": {incarnation: incarnation, container: container,
			reason: "pod still present",
			set: func(t *testing.T, p *podRig) {
				p.cluster.pods[pod.Namespace+"/"+pod.Name] = pod
				p.observe(t, pod)
			}},
		// The watch recorded nothing for this UID: a deletion nobody saw proves nothing.
		"no_final_state": {incarnation: incarnation, container: container,
			reason: "no final state recorded",
			set:    func(t *testing.T, p *podRig) {}},
		// A final object recorded under this UID that belongs to another pod.
		"final_names_another_pod": {incarnation: incarnation, container: container,
			reason: "final object names another pod",
			set: func(t *testing.T, p *podRig) {
				other := pod.DeepCopy()
				other.UID = k8stypes.UID(uuid.New().String())
				body, err := json.Marshal(other)
				if err != nil {
					t.Fatal(err)
				}
				if err := p.fencer.RecordFinalState(p.rig.ctx, uid, body); err != nil {
					t.Fatal(err)
				}
			}},
		// An incarnation the writer never wrote must not be read out of somebody else's line.
		"incarnation_never_written": {incarnation: unwritten, container: container,
			reason: "final object has no termination message for this incarnation",
			set:    func(t *testing.T, p *podRig) { p.observe(t, pod) },
		},
		// The evidence belongs to the container the writer ran in, not to any container of the pod.
		"another_container": {incarnation: incarnation, container: container + "-other",
			reason: "final object has no termination message for this incarnation",
			set:    func(t *testing.T, p *podRig) { p.observe(t, pod) },
		},
		// The reader matches whole lines. A runtime that flattened the file into one line would
		// destroy the evidence, and this control is what would catch it.
		"message_lines_merged": {incarnation: incarnation, container: container,
			reason: "final object has no termination message for this incarnation",
			set: func(t *testing.T, p *podRig) {
				p.observe(t, withMessage(t, pod, container, merged))
			}},
		// A read that failed is not a deletion.
		"pod_read_failed": {incarnation: incarnation, container: container,
			reason: "pod read failed",
			set: func(t *testing.T, p *podRig) {
				p.cluster.err = fmt.Errorf("the API server is unreachable")
				p.observe(t, pod)
			}},
	} {
		t.Run("control/"+name, func(t *testing.T) {
			t.Parallel()
			p := newPodRig(t)
			inc := p.registerIncarnation(t, tc.incarnation, uid, pod.Namespace, pod.Name, tc.container)
			tc.set(t, p)
			result := p.verifyIncarnation(t, inc)
			if result.Outcome != podOutcomeUnknown || result.Reason != tc.reason {
				t.Fatalf("verify_pod_deleted = %+v, want the unknown outcome for %q", result, tc.reason)
			}
			if fences := p.fencer.fenced(); len(fences) != 0 {
				t.Fatalf("a refused reading still fenced %+v", fences)
			}
		})
	}
}

// TestTerminationMessageThroughTheSandbox reads each runtime's captured final object with the
// gateway's own verify_pod_deleted. It is the cluster leg of
// dispatch://INFRA-9156/artifact/verification-md#b-c-stop: a runtime whose capture is missing has
// no result, and the runtime stays out of sandbox.pod_evidence_verified.
func TestTerminationMessageThroughTheSandbox(t *testing.T) {
	t.Parallel()
	for _, runtime := range sandboxRuntimes {
		t.Run(runtime, func(t *testing.T) {
			t.Parallel()
			capture := loadSandboxCapture(t, runtime)
			carriesNoClusterIdentifier(t, capture)
			sandboxEvidenceCases(t, capture, capture.pod(t))
		})
	}
}

// TestSandboxEvidenceControlsFireOnASyntheticPod runs the same case list over a reading this file
// builds, so the controls are known to fire before any pod runs on the protected cluster. It
// proves the matrix, not the runtimes: a pass here says nothing about gVisor or a microVM.
func TestSandboxEvidenceControlsFireOnASyntheticPod(t *testing.T) {
	t.Parallel()
	first, second := uuid.New().String(), uuid.New().String()
	pod := podWith(podUIDValue, first+"\n"+second+"\n")
	body, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	capture := sandboxCapture{
		Runtime:      "synthetic",
		Container:    podContainer,
		Incarnations: []string{first, second},
		Pod:          body,
	}
	carriesNoClusterIdentifier(t, capture)
	sandboxEvidenceCases(t, capture, capture.pod(t))
}
