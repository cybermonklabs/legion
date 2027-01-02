package sandbox

import (
	"fmt"
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const contractAnnotation = "legion.dev/daemon-api-version"

// Contracts are the number this daemon writes on each pod that it makes, and the least number of a pod
// whose launcher, shim and role-init it can serve.
type Contracts struct {
	Daemon, Floor int
}

type PodContract struct {
	Pod      string
	Recorded string
	Present  bool
}

func templateContract(annotations map[string]string) PodContract {
	raw, present := annotations[contractAnnotation]
	return PodContract{Recorded: raw, Present: present}
}

func (c Contracts) Below(pod PodContract) (runtime.DriftReason, bool) {
	below := func(made string) (runtime.DriftReason, bool) {
		return runtime.DriftReason{Kind: runtime.DriftFloor, Text: fmt.Sprintf("contract %s, below the floor %d", made, c.Floor)}, true
	}
	if !pod.Present {
		return below("(no record)")
	}
	made, err := strconv.Atoi(pod.Recorded)
	switch {
	case err != nil:
		return below(fmt.Sprintf("%q (cannot be read)", pod.Recorded))
	case made < c.Floor:
		return below(strconv.Itoa(made))
	}
	return runtime.DriftReason{}, false
}

// PodLacksProgram reads what the claim's launcher said in its hello, since neither the pod's image nor its
// contract says which programs its launcher runs.
func (r *Runtime) PodLacksProgram(token claim.Token, program string) (string, bool) {
	issue, _ := token.Issue()
	pod, live := r.IssuePodContract(issue)
	if !live || !r.launchers.LacksProgram(token, pod.Pod, program) {
		return "", false
	}
	return pod.Pod, true
}

func (r *Runtime) IssuePodContract(issue string) (PodContract, bool) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return PodContract{}, false
	}
	u, err := r.storedObject(name)
	if err != nil || u == nil {
		return PodContract{}, false
	}
	mode, _, _ := unstructured.NestedString(u.Object, "spec", "operatingMode")
	pod := r.storedPod(name)
	if liveness := r.podLiveness(pod, u.GetUID(), mode == modeSuspended, storedOwnsKeptVolume(u)); !liveness.live || liveness.stuck {
		return PodContract{}, false
	}
	recorded, present, _ := unstructured.NestedString(u.Object, "spec", "podTemplate", "metadata", "annotations", contractAnnotation)
	return PodContract{Pod: string(pod.UID), Recorded: recorded, Present: present}, true
}
