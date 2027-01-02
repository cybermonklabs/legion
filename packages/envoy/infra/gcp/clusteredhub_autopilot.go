package gcp

import (
	"math/big"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

type autopilotPod struct {
	name                      string
	cpuInput, memoryInput     string
	cpu, memory               *string
	defaultCPU, defaultMemory string
	memoryExamples            string
	sidecars                  []autopilotSidecar
	namedMachines             bool
}

type autopilotSidecar struct{ name, cpu, memory string }

var clusteredHubPodMinCPU = big.NewRat(1, 4)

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
	smaller, bounds := pod.cpuInput, "between 1 and 6.5 GiB"
	if pod.namedMachines {
		bounds = "at least 1 GiB"
	}
	switch {
	case gibPerCPU.Cmp(autopilotMinGiBPerCPU) < 0:
		smaller = pod.memoryInput
	case pod.namedMachines || gibPerCPU.Cmp(autopilotMaxGiBPerCPU) <= 0:
		return cpu, memory, nil
	}
	return "", "", core.InputErrorf(smaller, "%s %q and %s %q: %s must hold %s of memory per CPU, or Autopilot raises the smaller of the two",
		pod.cpuInput, cpu, pod.memoryInput, memory,
		subject(func(s autopilotSidecar) string { return s.cpu + " and " + s.memory }), bounds)
}
