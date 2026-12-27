package gcp

import (
	"math/big"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

type autopilotPod struct {
	name                      string
	cpuInput, memoryInput     string
	cpu, memory               *string
	defaultCPU, defaultMemory string
	memoryExamples            string
	namedMachines             bool
	sidecars                  []autopilotSidecar
}

type autopilotSidecar struct{ name, cpu, memory string }

var clusteredHubPodMinCPU = big.NewRat(1, 4)

const computeClassLabel = "cloud.google.com/compute-class"

func namedMachineClass(input string, name *string) (string, error) {
	if name == nil {
		return "", nil
	}
	switch {
	case *name == "":
		return "", core.InputErrorf(input, "%s is empty; leave it unset for no compute class", input)
	case len(*name) > 63 || !dnsSubdomain(*name):
		return "", core.InputErrorf(input, "%s %q must be a DNS subdomain of at most 63 characters: the name of a custom ComputeClass, which the hub pods select by a node label's value", input, *name)
	case strings.HasPrefix(*name, "autopilot") || strings.HasPrefix(*name, "gke"):
		return "", core.InputErrorf(input, "%s %q begins with a prefix GKE reserves for itself (autopilot or gke); name a custom ComputeClass of your own, whose priorities name machines", input, *name)
	}
	return *name, nil
}

func autopilotPodSize(pod autopilotPod) (cpu, memory string, err error) {
	cpu, podCPU, err := appQuantity(pod.cpuInput, pod.cpu, pod.defaultCPU, "1, 1500m or 2")
	if err != nil {
		return "", "", err
	}
	memory, podMemory, err := appQuantity(pod.memoryInput, pod.memory, pod.defaultMemory, pod.memoryExamples)
	if err != nil {
		return "", "", err
	}
	if pod.namedMachines {
		return cpu, memory, nil
	}
	sidecarCPU, sidecarMemory := new(big.Rat), new(big.Rat)
	for _, sidecar := range pod.sidecars {
		value, _ := quantityValue(sidecar.cpu)
		sidecarCPU.Add(sidecarCPU, value)
		value, _ = quantityValue(sidecar.memory)
		sidecarMemory.Add(sidecarMemory, value)
	}
	podCPU = new(big.Rat).Add(podCPU, sidecarCPU)
	podMemory = new(big.Rat).Add(podMemory, sidecarMemory)
	subject := func(size func(autopilotSidecar) string) string {
		if len(pod.sidecars) == 0 {
			return pod.name
		}
		sizes := make([]string, len(pod.sidecars))
		for i, sidecar := range pod.sidecars {
			sizes[i] = sidecar.name + "'s " + size(sidecar)
		}
		return "with " + strings.Join(sizes, " and ") + " " + pod.name
	}
	cpuOf := func(s autopilotSidecar) string { return s.cpu }
	memoryOf := func(s autopilotSidecar) string { return s.memory }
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
	smaller := pod.cpuInput
	if gibPerCPU.Cmp(autopilotMinGiBPerCPU) < 0 {
		smaller = pod.memoryInput
	}
	return "", "", core.InputErrorf(smaller, "%s %q and %s %q: %s must hold between 1 and 6.5 GiB of memory per CPU, or Autopilot raises the smaller of the two",
		pod.cpuInput, cpu, pod.memoryInput, memory,
		subject(func(s autopilotSidecar) string { return s.cpu + " and " + s.memory }))
}
