package gcp

import (
	"math/big"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

// autopilotPod is a pod Autopilot sizes: its main container, whose request and limit the inputs
// cpuInput and memoryInput set (cpu and memory, nil when unset for defaultCPU and defaultMemory),
// the sidecars beside it at fixed sizes, none for a pod of one container, and the init containers
// that run before it at fixed sizes, none for a pod without one. name is the pod as a refusal
// names it, such as "the hub pod", and memoryExamples the quantities a refusal of memoryInput
// suggests.
type autopilotPod struct {
	name                      string
	cpuInput, memoryInput     string
	cpu, memory               *string
	defaultCPU, defaultMemory string
	memoryExamples            string
	sidecars                  []autopilotContainer
	initContainers            []autopilotContainer
}

// autopilotContainer is a sidecar's or an init container's fixed size, request and limit, and its
// name as a refusal writes it before 's, such as "the reloader".
type autopilotContainer struct{ name, cpu, memory string }

// clusteredHubPodMinCPU is the least CPU Autopilot runs one of the clustered hub's pods at without
// raising its request: 250m, the general-purpose compute class's minimum for a pod with neither pod
// anti-affinity nor the safe-to-evict annotation, without bursting
// (https://cloud.google.com/kubernetes-engine/docs/concepts/autopilot-resource-requests,
// "Minimums and maximums for compute classes"). The hub's pods and its tailnet hosts carry
// neither: they spread by topology spread constraints alone. gcp:Dispatch's pods carry pod
// anti-affinity, so its floor is autopilotPodMinCPU, 500m. The memory floor, 512Mi, is the same for
// both shapes (autopilotPodMinMemory). A cluster with bursting runs pods as small as 50m and 52Mi,
// so these floors hold on a cluster with or without it.
var clusteredHubPodMinCPU = big.NewRat(1, 4)

// autopilotPodSize resolves pod's main container's CPU and memory (appQuantity's rules) and
// refuses a size at which Autopilot would not run the pod as rendered: the pod's effective
// request (effectiveRequest), its main container's and its sidecars' requests summed or its
// largest init container's, below clusteredHubPodMinCPU or autopilotPodMinMemory or outside the
// memory-per-CPU ratio (Autopilot raises the smaller of the two, so the refusal names that one's
// input), or above autopilotPodMaxCPU or autopilotPodMaxMemory (Autopilot rejects the pod). Each
// refusal is a core.InputError naming cpuInput or memoryInput, and quotes the sidecars' sizes it
// counted, where the pod has any. An init container's size is below every floor the refusals
// name, so where one decides the effective request the main container still needs the size each
// floor's refusal names, and the refusals name no init container.
func autopilotPodSize(pod autopilotPod) (cpu, memory string, err error) {
	cpu, podCPU, err := appQuantity(pod.cpuInput, pod.cpu, pod.defaultCPU, "1, 1500m or 2")
	if err != nil {
		return "", "", err
	}
	memory, podMemory, err := appQuantity(pod.memoryInput, pod.memory, pod.defaultMemory, pod.memoryExamples)
	if err != nil {
		return "", "", err
	}
	sidecarCPU, sidecarMemory := new(big.Rat), new(big.Rat)
	for _, sidecar := range pod.sidecars {
		value, _ := quantityValue(sidecar.cpu)
		sidecarCPU.Add(sidecarCPU, value)
		value, _ = quantityValue(sidecar.memory)
		sidecarMemory.Add(sidecarMemory, value)
	}
	initCPU, initMemory := make([]*big.Rat, len(pod.initContainers)), make([]*big.Rat, len(pod.initContainers))
	for i, container := range pod.initContainers {
		initCPU[i], _ = quantityValue(container.cpu)
		initMemory[i], _ = quantityValue(container.memory)
	}
	podCPU = effectiveRequest(new(big.Rat).Add(podCPU, sidecarCPU), initCPU...)
	podMemory = effectiveRequest(new(big.Rat).Add(podMemory, sidecarMemory), initMemory...)
	// subject is the refusal's subject: the pod as a sentence names it, with each sidecar's size
	// before it as size writes it, and the pod's name alone for a pod of one container.
	subject := func(size func(autopilotContainer) string) string {
		if len(pod.sidecars) == 0 {
			return pod.name
		}
		sizes := make([]string, len(pod.sidecars))
		for i, sidecar := range pod.sidecars {
			sizes[i] = sidecar.name + "'s " + size(sidecar)
		}
		return "with " + strings.Join(sizes, " and ") + " " + pod.name
	}
	cpuOf := func(s autopilotContainer) string { return s.cpu }
	memoryOf := func(s autopilotContainer) string { return s.memory }
	switch {
	case podCPU.Cmp(clusteredHubPodMinCPU) < 0:
		return "", "", core.InputErrorf(pod.cpuInput, "%s %q must be at least %s: %s would request less than %s, below which Autopilot raises a pod with neither pod anti-affinity nor the safe-to-evict annotation",
			pod.cpuInput, cpu, milliCPU(new(big.Rat).Sub(clusteredHubPodMinCPU, sidecarCPU)), subject(cpuOf), milliCPU(clusteredHubPodMinCPU))
	case podCPU.Cmp(autopilotPodMaxCPU) > 0:
		return "", "", core.InputErrorf(pod.cpuInput, "%s %q must be at most %s: %s would request above %s CPU, and Autopilot rejects such a pod",
			pod.cpuInput, cpu, milliCPU(new(big.Rat).Sub(autopilotPodMaxCPU, sidecarCPU)), subject(cpuOf), autopilotPodMaxCPU.RatString())
	case podMemory.Cmp(autopilotPodMinMemory) < 0:
		return "", "", core.InputErrorf(pod.memoryInput, "%s %q must be at least %s: %s would request less than %s, below which Autopilot raises it",
			pod.memoryInput, memory, mebibytes(new(big.Rat).Sub(autopilotPodMinMemory, sidecarMemory)), subject(memoryOf), mebibytes(autopilotPodMinMemory))
	case podMemory.Cmp(autopilotPodMaxMemory) > 0:
		return "", "", core.InputErrorf(pod.memoryInput, "%s %q must be at most %s: %s would request above 110Gi, and Autopilot rejects such a pod",
			pod.memoryInput, memory, mebibytes(new(big.Rat).Sub(autopilotPodMaxMemory, sidecarMemory)), subject(memoryOf))
	}
	gibPerCPU := new(big.Rat).Quo(podMemory, podCPU)
	gibPerCPU.Quo(gibPerCPU, gibibyte)
	if gibPerCPU.Cmp(autopilotMinGiBPerCPU) >= 0 && gibPerCPU.Cmp(autopilotMaxGiBPerCPU) <= 0 {
		return cpu, memory, nil
	}
	smaller := pod.cpuInput // too much memory per CPU: Autopilot raises the CPU
	if gibPerCPU.Cmp(autopilotMinGiBPerCPU) < 0 {
		smaller = pod.memoryInput
	}
	return "", "", core.InputErrorf(smaller, "%s %q and %s %q: %s must hold between 1 and 6.5 GiB of memory per CPU, or Autopilot raises the smaller of the two",
		pod.cpuInput, cpu, pod.memoryInput, memory,
		subject(func(s autopilotContainer) string { return s.cpu + " and " + s.memory }))
}

// effectiveRequest is a pod's effective request of one resource, the request the scheduler places
// the pod by and Autopilot bills it for: the larger of appSum, its app containers' requests
// summed, and the largest request of any one init container. Init containers run one at a time,
// each to its end, before any app container starts, so the pod never runs two of them, nor one
// beside an app container (Kubernetes, "Init Containers", "Resource sharing within containers";
// https://cloud.google.com/kubernetes-engine/docs/concepts/autopilot-resource-requests, "Init
// containers"). An init container smaller than appSum changes nothing.
func effectiveRequest(appSum *big.Rat, initRequests ...*big.Rat) *big.Rat {
	effective := appSum
	for _, request := range initRequests {
		if request.Cmp(effective) > 0 {
			effective = request
		}
	}
	return effective
}
