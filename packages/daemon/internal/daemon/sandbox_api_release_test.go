package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
)

func (a *issueSandboxAPI) newDiskLocked(name string) {
	a.diskCount++
	a.disks[name], a.diskIDs[name] = true, fmt.Sprintf("%sdisk-%d", a.prefix, a.diskCount)
}

func (a *issueSandboxAPI) disk(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.disks[name]
}

func (a *issueSandboxAPI) diskID(name string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.diskIDs[name]
}

func (a *issueSandboxAPI) sandboxNames() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	names := make([]string, 0, len(a.objects["sandboxes"]))
	for name := range a.objects["sandboxes"] {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (a *issueSandboxAPI) createdNames() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.created)
}

func (a *issueSandboxAPI) madeByAnOlderDaemon(name, image string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	heldSandbox, ok := a.objects["sandboxes"][name]
	heldPod, podOK := a.objects["pods"][name]
	if !ok || !podOK {
		return false
	}
	runs := func(spec map[string]any) {
		for _, key := range []string{"initContainers", "containers"} {
			containers, _ := spec[key].([]any)
			for _, c := range containers {
				if container, _ := c.(map[string]any); container != nil {
					container["image"] = image
				}
			}
		}
	}
	object := kubeClone(heldSandbox)
	template, _ := object["spec"].(map[string]any)["podTemplate"].(map[string]any)
	if template == nil {
		return false
	}
	if spec, _ := template["spec"].(map[string]any); spec != nil {
		runs(spec)
	}
	meta, _ := template["metadata"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	var shape map[string]any
	if recorded, _ := annotations["legion.dev/pod-shape"].(string); json.Unmarshal([]byte(recorded), &shape) != nil {
		return false
	}
	shape["image"] = image
	encoded, err := json.Marshal(shape)
	if err != nil {
		return false
	}
	annotations["legion.dev/pod-shape"] = string(encoded)
	annotations[olderDaemonContractAnnotation] = strconv.Itoa(api.DaemonAPIFloor() - 1)
	a.putLocked("sandboxes", name, object)
	pod := kubeClone(heldPod)
	spec, _ := pod["spec"].(map[string]any)
	runs(spec)
	pod["status"] = sandboxPodStatus(spec)
	a.putLocked("pods", name, pod)
	return true
}

const olderDaemonContractAnnotation = "legion.dev/daemon-api-version"

func (a *issueSandboxAPI) deleteEverySandbox() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	foreground := metav1.DeletePropagationForeground
	var names []string
	for name := range a.objects["sandboxes"] {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		a.deleteLocked("sandboxes", name)
		a.deletes[name] = metav1.DeleteOptions{PropagationPolicy: &foreground}
		delete(a.disks, name)
		delete(a.diskIDs, name)
	}
	return names
}
