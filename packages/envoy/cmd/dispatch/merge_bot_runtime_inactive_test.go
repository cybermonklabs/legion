package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const runtimeFastStagingInterval = 2 * time.Second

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

// The inactive cases wait out a fast staging interval, so the constant must be the bot's
// FastIntervals' (the server's DISPATCH_TEST_MERGE_BOT_FAST).
func TestRuntimeFastStagingIntervalIsTheBotsOwn(t *testing.T) {
	if got := mergebot.FastIntervals().Staging; runtimeFastStagingInterval != got {
		t.Fatalf("runtimeFastStagingInterval is %s; the bot's FastIntervals().Staging is %s", runtimeFastStagingInterval, got)
	}
}
