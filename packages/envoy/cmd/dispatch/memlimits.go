package main

import (
	"os"
	"runtime/debug"

	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
)

var (
	processLookupEnv = os.LookupEnv
	containerMemory  = memorybudget.Container
	setMemoryLimit   = debug.SetMemoryLimit
)

func applyGoLimit(limitFor func(int64) int64) bool {
	return setGoLimit(processLookupEnv, limitFor(containerMemory()), setMemoryLimit)
}

type agentMemory struct {
	Ceiling    int64
	AgentLimit int64
	Slots      int
}

const (
	agentCeilingMost = 4 << 30
	agentLimitMost   = 3 << 30
	agentSlots       = 8
)

func agentLimits(container int64) agentMemory {
	limits := agentMemory{Ceiling: agentCeilingMost, AgentLimit: agentLimitMost, Slots: agentSlots}
	if container <= 0 {
		return limits
	}
	limits.Ceiling = min(agentCeilingMost, container/6)
	limits.AgentLimit = min(agentLimitMost, container/8)
	return limits
}

func serverGoLimit(container int64) int64 {
	if container <= 0 {
		return 0
	}
	return container / 10 * 9
}

func workerGoLimit(container int64) int64 {
	if container <= 0 {
		return agentLimitMost
	}
	return min(agentLimitMost, container/4*3)
}

func setGoLimit(lookupEnv func(string) (string, bool), limit int64, set func(int64) int64) bool {
	if _, own := lookupEnv("GOMEMLIMIT"); own || limit <= 0 {
		return false
	}
	set(limit)
	return true
}
