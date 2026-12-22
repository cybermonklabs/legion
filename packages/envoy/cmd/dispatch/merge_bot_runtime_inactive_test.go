package main

import "strings"

// inactiveStepsAfter counts the bot steps that returned after the step that recorded group. Inside
// that step the bot logs the group's record line ("recorded the group it would build ...
// group=<id>") before the overlay's step-completion line, and the process writes its output in
// order, so each completion line after the record line is the recording step's or a later one's;
// an earlier step's comes before it. A group never recorded counts none.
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

// inactiveStepDone reports whether the bot step that recorded group has returned.
func inactiveStepDone(output, group string) bool {
	return inactiveStepsAfter(output, group) > 0
}
