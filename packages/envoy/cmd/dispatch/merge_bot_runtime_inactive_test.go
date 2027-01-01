//go:build testhooks

package main

import "github.com/cybermonklabs/legion/packages/envoy/dispatchlog"

func inactiveStepsAfter(output, group string) int {
	lines := dispatchlog.ServerLines(output)
	recorded := logLine("dispatch: merge bot: recorded the group it would build", "group", group)
	for i, line := range lines {
		if !recorded.holds(line) {
			continue
		}
		steps := 0
		for _, later := range lines[i+1:] {
			if later.Message == "runtime inactive bot step completed" {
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
