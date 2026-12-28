package stepreport

import (
	"fmt"
	"time"
)

type Sample struct {
	Received, Answered, NextRequest time.Time
	ToolRun                         time.Duration
}

func Measure(s Sample) (harness, withTool time.Duration) {
	withTool = s.NextRequest.Sub(s.Answered)
	harness = withTool - s.ToolRun
	return harness, withTool
}

const p99Target = 20 * time.Millisecond

func Report(harnessP50, harnessP99, withToolP50, withToolP99 time.Duration) string {
	verdict := "target met"
	if harnessP99 > p99Target {
		verdict = "over target"
	}
	return fmt.Sprintf("harness time per step: p50 %s, p99 %s (%s, p99 target %s)\nstep time with tool: p50 %s, p99 %s",
		harnessP50, harnessP99, verdict, p99Target, withToolP50, withToolP99)
}
