package main

import (
	"strings"
	"testing"
)

// inactiveStepDone reports whether the bot step that recorded group has returned. Inside that step
// the bot logs the group's record line ("recorded the group it would build ... group=<id>") before
// the overlay's step-completion line, and the process writes its output in order, so a completion
// line after the record line is the recording step's or a later one's; an earlier step's comes
// before it.
func inactiveStepDone(output, group string) bool {
	lines := strings.Split(output, "\n")
	for i, line := range lines {
		if !strings.Contains(line, "recorded the group it would build") || !strings.Contains(line, "group="+group) {
			continue
		}
		for _, later := range lines[i+1:] {
			if strings.Contains(later, "runtime inactive bot step completed") {
				return true
			}
		}
		return false
	}
	return false
}

// The order a reviewer's probe found: an earlier step's completion that the test reads only after
// the group is recorded, with the recording step still held, must not pass the barrier.
func TestMergeBotRuntimeInactiveStepDoneWaitsForTheRecordingStep(t *testing.T) {
	const group = "019404f0-0000-7000-8000-000000000002"
	const completed = "INFO runtime inactive bot step completed"
	record := "INFO dispatch: merge bot: recorded the group it would build repo=acme/widgets group=" + group + " mode=print"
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
