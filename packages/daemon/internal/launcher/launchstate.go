package launcher

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/launchreport"
)

// launchClockOr is the monotonic clock a reporting generation's decision and its admissions read.
func (c Config) launchClockOr() func() (int64, error) {
	if c.launchClock != nil {
		return c.launchClock
	}
	return launchreport.MonotonicNow
}

// reportWindow is how long after its arm a reporting launch has to prepare and commit its child, and
// how long a first client of the session database waits for that report from its admission's start.
const reportWindow = 2 * time.Second

// launchDecision is a reporting generation's answer to which process its launch reported.
type launchDecision int

const (
	// decisionPending: the report may still commit.
	decisionPending launchDecision = iota
	// decisionReported: the prepared child committed; it alone is the agent.
	decisionReported
	// decisionRefused: the prepared child sent a report the launcher rejected; no process is the agent.
	decisionRefused
	// decisionFallback: no report committed; the rule of a launch without a report applies.
	decisionFallback
)

func (d launchDecision) String() string {
	switch d {
	case decisionPending:
		return "pending"
	case decisionReported:
		return "reported"
	case decisionRefused:
		return "refused"
	case decisionFallback:
		return "fallback"
	}
	return "unknown"
}
