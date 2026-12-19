package main

import (
	"strings"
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

// The order a reviewer's probe found: an earlier step's completion that the test reads only after
// the group is recorded, with the recording step still held, must not pass the barrier.
func TestMergeBotRuntimeInactiveStepDoneWaitsForTheRecordingStep(t *testing.T) {
	const group = "019404f0-0000-7000-8000-000000000002"
	const completed = `{"time":"2026-12-18T17:51:17.021222846Z","severity":"INFO","message":"runtime inactive bot step completed"}`
	record := `{"time":"2026-12-18T17:51:17.027262853Z","severity":"INFO","message":"dispatch: merge bot: recorded the group it would build","repo":"acme/widgets","group":"` + group + `","mode":"print"}`
	other := strings.Replace(record, group, "01a2782f-0000-7000-8000-000000000000", 1)
	for _, tc := range []struct {
		name, output string
		want         bool
	}{
		{"an earlier step's completion read late while the recording step is held", completed + "\n" + record + "\n", false},
		{"another group's record and completion", other + "\n" + completed + "\n", false},
		{"the recording step's own completion", completed + "\n" + record + "\n" + completed + "\n", true},
	} {
		if got := inactiveStepDone(tc.output, group); got != tc.want {
			t.Errorf("%s: inactiveStepDone = %t, want %t", tc.name, got, tc.want)
		}
	}
}
