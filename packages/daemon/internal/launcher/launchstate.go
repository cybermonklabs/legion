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

// armWindow is how long after a reporting generation starts its slot has to arm. A report whose slot
// has not armed by then falls back, so a slot that keeps the endpoint open and never arms cannot hold
// the generation pending. The setup command of the start script runs before the arm, so the window is
// five times the daemon's default registration deadline (360 s), past which a launch whose agent has
// not registered is retired anyway.
const armWindow = 30 * time.Minute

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
