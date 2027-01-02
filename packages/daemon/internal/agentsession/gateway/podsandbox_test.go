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

// The sandbox captures answer one question that no unit test can: does the executor's termination
// file, in the exact place the issue pod ships it, reach the deleted Pod's final object under the
// runtime the pod ran in? The fixtures come from one run on the production cluster, one bare Pod
// per runtime, from Pods that scripts/e2e/pod-evidence-pods.py derives from the daemon's own
// render of the issue pod. The release container keeps the shipping container's termination path,
// policy, securityContext and the mounts that hold the file's directory. The issue pod's executor is
// a child of the launcher in that container, so one file collects every executor incarnation of the
// container's life, and the kubelet reports it only when the container ends: the release container
// runs the shipped writer (legion-harness executor write-termination-evidence) once for each of the
// 26 incarnations the writer allows in one file, and the Pod is deleted while it runs, under a
// precondition on its UID. scripts/e2e/pod-evidence-fixture.py turns the run's watch stream into
// these files.
//
// Each fixture names the venue of the node its pod ran on. c-stop counts no staging pod, so a
// staging run of the same Pods is a rehearsal: the test judges its bytes and still fails, and the
// runtime stays UNKNOWN.
//
// The same Pod may carry diagnostic containers that put the file elsewhere. They are diagnostics:
// this check reads only the release container, and no diagnostic can stand in for it. A
// diagnostic's line serves here only as a negative control, a line the release container never
// wrote.
//
// The fixtures carry no cluster identifier. The capture's own pod name, namespace, UID, node,
// addresses and incarnation identifiers are substituted for this package's test constants, so the
// bytes under test keep the shape the runtime produced and name nothing that ran. The run's own
// record, with its clock readings, lives on dispatch://INFRA-9156.
//
// A missing capture fails. A runtime whose evidence was never captured is UNKNOWN, and UNKNOWN is
// never a pass: nothing here skips.
var sandboxRuntimes = []string{"gvisor", "microvm"}

// sandboxContainer is one container of the captured pod: its shape, its name, the path of its
// termination file, and the incarnations its writer wrote in one container start.
type sandboxContainer struct {
	Shape        string   `json:"shape"`
	Name         string   `json:"name"`
	Path         string   `json:"path"`
	Incarnations []string `json:"incarnations"`
}

// sandboxCapture is one runtime's reading: the final object of the deleted pod, its release
// container with the shipping mount, and any diagnostic containers.
type sandboxCapture struct {
	Runtime     string             `json:"runtime"`
	Release     sandboxContainer   `json:"release"`
	Diagnostics []sandboxContainer `json:"diagnostics"`
	Venue       string             `json:"venue"`
	Pod         json.RawMessage    `json:"pod"`
}

func loadSandboxCapture(t *testing.T, runtime string) sandboxCapture {
	t.Helper()
	path := filepath.Join("testdata", "sandbox-"+runtime+".json")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no capture for the %s runtime at %s: %v\n"+
			"This check has no result without one. Run the staging check termination-evidence with the "+
			"Pods from scripts/e2e/pod-evidence-pods.py, and scripts/e2e/pod-evidence-fixture.py over "+
			"its artifact.", runtime, path, err)
	}
	var capture sandboxCapture
	if err := json.Unmarshal(body, &capture); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if capture.Runtime != runtime {
		t.Fatalf("%s names the runtime %q", path, capture.Runtime)
	}
	r := capture.Release
	if r.Shape != "shipping" || r.Name == "" || r.Path == "" || len(r.Incarnations) != maxIncarnationsPerContainer {
		t.Fatalf("%s release container is %+v, want the shipping mount with its name, path and the %d "+
			"incarnations its writer wrote in one container's life", path, r, maxIncarnationsPerContainer)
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
	for _, container := range append([]sandboxContainer{c.Release}, c.Diagnostics...) {
		for _, incarnation := range container.Incarnations {
			if _, err := uuid.Parse(incarnation); err != nil {
				t.Fatalf("the %s capture's %s incarnation %q is no UUID: %v",
					c.Runtime, container.Shape, incarnation, err)
			}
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

// terminationMessage reads the message the runtime recorded for one container, from either
// container state, as the reader does.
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

// withMessage copies the pod and puts another message on one container.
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

const noMessageForIncarnation = "final object has no termination message for this incarnation"

// wantRefused asserts the gateway's own verify_pod_deleted refused with exactly this reason.
func wantRefused(t *testing.T, p *podRig, inc uuid.UUID, reason string) {
	t.Helper()
	result := p.verifyIncarnation(t, inc)
	if result.Outcome != podOutcomeUnknown || result.Reason != reason {
		t.Fatalf("verify_pod_deleted = %+v, want the unknown outcome for %q", result, reason)
	}
}

// sandboxPodControls are the refusals about the pod rather than about any one container: they run
// once per reading, over its first container. Each names the refusal it must produce, so a reader
// that stopped judging one of them fails here rather than answering "deleted" for everything.
func sandboxPodControls(t *testing.T, pod *corev1.Pod, container sandboxContainer) {
	t.Helper()
	uid := string(pod.UID)
	for name, tc := range map[string]struct {
		reason string
		set    func(t *testing.T, p *podRig)
	}{
		// The pod is still there under the UID the log registered, so nothing was deleted.
		"pod_still_present": {reason: "pod still present", set: func(t *testing.T, p *podRig) {
			p.cluster.pods[pod.Namespace+"/"+pod.Name] = pod
			p.observe(t, pod)
		}},
		// The watch recorded nothing for this UID: a deletion nobody saw proves nothing.
		"no_final_state": {reason: "no final state recorded", set: func(t *testing.T, p *podRig) {}},
		// A final object kept under this UID that is another pod's. The log's own function refuses
		// to store one, so this stands for a store that holds one anyway: the reader must still
		// refuse it on its own.
		"final_names_another_pod": {reason: "final object names another pod", set: func(t *testing.T, p *podRig) {
			other := pod.DeepCopy()
			other.UID = k8stypes.UID(uuid.NewString())
			p.fencer.mu.Lock()
			defer p.fencer.mu.Unlock()
			p.fencer.finals[uid] = other
		}},
		// A read that failed is not a deletion.
		"pod_read_failed": {reason: "pod read failed", set: func(t *testing.T, p *podRig) {
			p.cluster.err = fmt.Errorf("the API server is unreachable")
			p.observe(t, pod)
		}},
	} {
		t.Run("control/"+name, func(t *testing.T) {
			t.Parallel()
			p := newPodRig(t)
			inc := p.registerIncarnation(t, container.Incarnations[0], uid, pod.Namespace, pod.Name, container.Name)
			tc.set(t, p)
			wantRefused(t, p, inc, tc.reason)
			if fences := p.fencer.fenced(); len(fences) != 0 {
				t.Fatalf("a refused reading still fenced %+v", fences)
			}
		})
	}
}

// sandboxContainerCases drives the gateway's own verify_pod_deleted over one container of the
// reading: every line its writer wrote is proved, and the controls about this container refuse.
// neighbour is another container of the same pod, or nil when the pod has one.
func sandboxContainerCases(t *testing.T, pod *corev1.Pod, container sandboxContainer, neighbour *sandboxContainer) {
	t.Helper()
	uid := string(pod.UID)

	t.Run("deleted", func(t *testing.T) {
		t.Parallel()
		p := newPodRig(t)
		var incs []uuid.UUID
		for _, incarnation := range container.Incarnations {
			incs = append(incs, p.registerIncarnation(t, incarnation, uid, pod.Namespace, pod.Name, container.Name))
		}
		p.observe(t, pod)
		for i, inc := range incs {
			result := p.verifyIncarnation(t, inc)
			if result.Outcome != podOutcomeDeleted || result.Evidence != "termination_message" {
				t.Fatalf("line %d: verify_pod_deleted = %+v, want the deleted outcome on the termination message",
					i+1, result)
			}
		}
		fences := p.fencer.fenced()
		if len(fences) != len(incs) {
			t.Fatalf("fences = %+v, want one pod_deleted fence for each of the %d lines", fences, len(incs))
		}
		for i, fence := range fences {
			if fence.Incarnation != incs[i] || fence.HostRef != "pod:"+uid ||
				fence.Method != "pod_deleted" || fence.Proof != podVerified {
				t.Fatalf("fence %d = %+v, want pod_deleted for %s proved by the termination message", i, fence, incs[i])
			}
		}
	})

	// These read the object as the runtime left it. Their incarnations differ, so one rig holds them.
	t.Run("control/refused", func(t *testing.T) {
		t.Parallel()
		p := newPodRig(t)
		p.observe(t, pod)
		cases := []struct{ name, incarnation, container string }{
			// An incarnation the writer never wrote must not be read out of somebody else's line.
			{"incarnation_never_written", uuid.NewString(), container.Name},
			// The evidence belongs to the container the writer ran in, not to any container of the pod.
			{"another_container", container.Incarnations[0], container.Name + "-other"},
		}
		if neighbour != nil {
			// A line another container of the same pod wrote proves nothing about this container.
			cases = append(cases, struct{ name, incarnation, container string }{
				"neighbour_container_incarnation", neighbour.Incarnations[0], container.Name})
		}
		for _, tc := range cases {
			inc := p.registerIncarnation(t, tc.incarnation, uid, pod.Namespace, pod.Name, tc.container)
			t.Run(tc.name, func(t *testing.T) { wantRefused(t, p, inc, noMessageForIncarnation) })
		}
		if fences := p.fencer.fenced(); len(fences) != 0 {
			t.Fatalf("a refused reading still fenced %+v", fences)
		}
	})

	// The reader matches whole lines. A runtime that flattened the file into one line would destroy
	// the evidence, and this control is what would catch it.
	t.Run("control/message_lines_merged", func(t *testing.T) {
		t.Parallel()
		message := terminationMessage(t, pod, container.Name)
		merged := strings.ReplaceAll(strings.ReplaceAll(message, "\r\n", " "), "\n", " ")
		p := newPodRig(t)
		inc := p.registerIncarnation(t, container.Incarnations[0], uid, pod.Namespace, pod.Name, container.Name)
		p.observe(t, withMessage(t, pod, container.Name, merged))
		wantRefused(t, p, inc, noMessageForIncarnation)
		if fences := p.fencer.fenced(); len(fences) != 0 {
			t.Fatalf("a refused reading still fenced %+v", fences)
		}
	})

	// The kubelet reports the file only when the container ends. A final object whose container
	// still runs carries no message for it, so not even the last incarnation may be proved from it.
	t.Run("control/container_not_ended", func(t *testing.T) {
		t.Parallel()
		running := pod.DeepCopy()
		for i := range running.Status.ContainerStatuses {
			if running.Status.ContainerStatuses[i].Name == container.Name {
				running.Status.ContainerStatuses[i].State = corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
				running.Status.ContainerStatuses[i].LastTerminationState = corev1.ContainerState{}
			}
		}
		p := newPodRig(t)
		last := container.Incarnations[len(container.Incarnations)-1]
		inc := p.registerIncarnation(t, last, uid, pod.Namespace, pod.Name, container.Name)
		p.observe(t, running)
		wantRefused(t, p, inc, noMessageForIncarnation)
		if fences := p.fencer.fenced(); len(fences) != 0 {
			t.Fatalf("a refused reading still fenced %+v", fences)
		}
	})
}

// sandboxEvidence judges the release container alone: the pod controls once, then its own cases.
// A diagnostic container's line, when the pod has one, serves only as the neighbour control.
func sandboxEvidence(t *testing.T, c sandboxCapture) {
	t.Helper()
	pod := c.pod(t)
	sandboxPodControls(t, pod, c.Release)
	var neighbour *sandboxContainer
	if len(c.Diagnostics) > 0 {
		neighbour = &c.Diagnostics[0]
	}
	t.Run("release", func(t *testing.T) {
		t.Parallel()
		sandboxContainerCases(t, pod, c.Release, neighbour)
	})
}

// TestTerminationMessageThroughTheSandbox reads each runtime's captured final object with the
// gateway's own verify_pod_deleted. It is the cluster leg of
// dispatch://INFRA-9156/artifact/verification-md#b-c-stop: a runtime whose capture is missing, or
// whose capture did not run on the production cluster, has no result, and the runtime stays out of
// sandbox.pod_evidence_verified.
func TestTerminationMessageThroughTheSandbox(t *testing.T) {
	t.Parallel()
	for _, runtime := range sandboxRuntimes {
		t.Run(runtime, func(t *testing.T) {
			t.Parallel()
			capture := loadSandboxCapture(t, runtime)
			carriesNoClusterIdentifier(t, capture)
			sandboxEvidence(t, capture)
			if capture.Venue != "production" {
				t.Errorf("the %s capture ran at venue %q. c-stop counts only a run on the production cluster, "+
					"so the judgment above is a rehearsal and the %s runtime stays UNKNOWN", runtime, capture.Venue, runtime)
			}
		})
	}
}

// maxIncarnationsPerContainer is the most incarnations the writer puts in one termination file, so
// the most one container's life reports.
const maxIncarnationsPerContainer = 26

// writtenLines is what the writer leaves in the file after writing each incarnation in order: an
// empty line before each incarnation line.
func writtenLines(incarnations []string) string {
	var b strings.Builder
	for _, incarnation := range incarnations {
		b.WriteString("\n" + incarnation + "\n")
	}
	return b.String()
}

// TestSandboxEvidenceControlsFireOnASyntheticPod runs the same cases over a reading this file
// builds, a pod of two containers, so the controls are known to fire before any pod runs on the
// protected cluster. The release container holds a full container's life of incarnations. It proves
// the matrix, not the runtimes: a pass here says nothing about gVisor or a microVM.
func TestSandboxEvidenceControlsFireOnASyntheticPod(t *testing.T) {
	t.Parallel()
	lines := make([]string, maxIncarnationsPerContainer+2)
	for i := range lines {
		lines[i] = uuid.NewString()
	}
	release, neighbourLines := lines[:maxIncarnationsPerContainer], lines[maxIncarnationsPerContainer:]
	const neighbour = podContainer + "-neighbour"
	pod := podWith(podUIDValue, writtenLines(release))
	pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{
		Name:  neighbour,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: writtenLines(neighbourLines)}},
	})
	body, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	capture := sandboxCapture{
		Runtime: "synthetic",
		Release: sandboxContainer{Shape: "shipping", Name: podContainer,
			Path: "/run/legion-executor/termination-log", Incarnations: release},
		Diagnostics: []sandboxContainer{{Shape: "default", Name: neighbour,
			Path: "/dev/termination-log", Incarnations: neighbourLines}},
		Pod: body,
	}
	carriesNoClusterIdentifier(t, capture)
	sandboxEvidence(t, capture)
}
