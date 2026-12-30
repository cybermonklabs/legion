//go:build testhooks

package apitest

import (
	"strings"
)

const AskRewriteStopped = "the rewrite did not finish"

func StreamFrames(text string) []string {
	var frames []string
	for _, block := range strings.Split(strings.TrimSpace(text), "\n\n") {
		var event, data string
		for _, line := range strings.Split(block, "\n") {
			if value, ok := strings.CutPrefix(line, "event: "); ok {
				event = value
			} else if value, ok := strings.CutPrefix(line, "data: "); ok {
				data = value
			}
		}
		if event != "" {
			frames = append(frames, event+" "+data)
		}
	}
	return frames
}
