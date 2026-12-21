package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/logtest"
)

// runtimeFastStagingInterval is the staging interval of mergebot.FastIntervals, which the inactive
// cases' server runs on (TestRuntimeFastStagingIntervalIsTheBotsOwn holds the two equal).
const runtimeFastStagingInterval = 2 * time.Second

// inactiveStepsAfter counts the bot steps that returned after the step that recorded group. Inside
// that step the bot logs the group's record line ("dispatch: merge bot: recorded the group it would
// build", its group attribute the group's id) before the overlay's step-completion line, and the
// process writes its output in order, so each completion line after the record line is the
// recording step's or a later one's; an earlier step's comes before it. A group never recorded
// counts none.
func inactiveStepsAfter(output, group string) int {
	lines := logtest.ServerLines(output)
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

// inactiveStepDone reports whether the bot step that recorded group has returned.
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
