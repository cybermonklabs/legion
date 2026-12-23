package main

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

var runtimeFastStagingInterval = mergebot.FastIntervals().Staging

func inactiveStepsAfter(output, group string) int {
	lines := strings.Split(output, "\n")
	for i, line := range lines {
		if !strings.Contains(line, "recorded the group it would build") || !strings.Contains(line, "group="+group) {
			continue
		}
		steps := 0
		for _, later := range lines[i+1:] {
			if strings.Contains(later, "runtime inactive bot step completed") {
				steps++
			}
		}
		return steps
	}
	return 0
}

func inactiveStepDone(output, group string) bool {
	return inactiveStepsAfter(output, group) > 0
}
