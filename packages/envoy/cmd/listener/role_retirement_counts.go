package main

import (
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The role retirement counts are this listener's evidence of how much the role lane and the
// takeover lane are still used, which the readers that decide whether they can be retired read. A
// count belongs to one process lifetime, named by the start-time gauge's machine and value
// (startTimeMetric): it starts at 0 and only rises, so a restart starts a new lifetime and never
// continues the last one.
const (
	// roleLaneArrivalsMetric counts the messages the role lane's core subscription hands this
	// listener (coreNATSDeliveryHandler), by the family of their subject, before any decode.
	roleLaneArrivalsMetric = "envoy_role_lane_arrivals"
	// roleTakeoverReadsMetric counts the stored takeover and handover records the takeover lane's
	// reads reached: a takeover pass's (passRecords) and a successor read's (handoverSuccessors).
	roleTakeoverReadsMetric = "envoy_role_takeover_reads"
	// rolePublishAttemptsMetric counts this listener's bus publish attempts on the role lane and on
	// the takeover lane, by the family of the subject each goes out on (publishAttempt).
	rolePublishAttemptsMetric = "envoy_role_publish_attempts"
	// roleExceptionPublishAttemptsMetric counts this listener's bus publish attempts on a role
	// lane's exception lane, which publishDeliveryException and publishRefusalException make.
	roleExceptionPublishAttemptsMetric = "envoy_role_exception_publish_attempts"
)

// roleRetirementCountsLogLine is the message of the line that carries the counts and the
// start-time gauge (logMetrics). A reader takes a lifetime as covered from its first such line,
// which the listener writes before /metrics serves and before the role lane subscribes, through a
// line every roleRetirementCountsLogInterval, to its last, written at shutdown once the role lane
// and the main client have drained (stopListener), the one line with the attribute final set to
// true. A lifetime, or a stretch of one, with no line, and a lifetime whose lines end with no final
// one, is unknown to it from its last line on, never 0.
const roleRetirementCountsLogLine = "listener role retirement counts"

// roleRetirementCountsLogInterval is how often the listener logs roleRetirementCountsLogLine.
const roleRetirementCountsLogInterval = time.Minute

// roleRetirementMetrics are the metrics roleRetirementCountsLogLine carries.
var roleRetirementMetrics = []string{roleLaneArrivalsMetric, roleTakeoverReadsMetric, rolePublishAttemptsMetric, roleExceptionPublishAttemptsMetric, startTimeMetric}

// roleRetirementCounts holds the counts. A nil one counts nothing, as a nil metrics.Counter does:
// every listener test that builds a delivery configuration or deps by hand leaves it unset, and
// main.go sets the one it registers on each it builds.
type roleRetirementCounts struct {
	roleArrivals             atomic.Int64
	otherArrivals            atomic.Int64
	takeoverReads            atomic.Int64
	rolePublishAttempts      atomic.Int64
	takeoverPublishAttempts  atomic.Int64
	exceptionPublishAttempts atomic.Int64
}

// newRoleRetirementCounts registers every series of the counts on met and returns them. Each is a
// gauge set (metrics.Registry.NewGaugeSetFunc) rather than a counter because a counter writes a
// series only once it is incremented, and a reader must find every series, at 0, from the first
// scrape and the first line on, so that a 0 it reads is a count and not a series not yet written.
func newRoleRetirementCounts(met *metrics.Registry) *roleRetirementCounts {
	counts := &roleRetirementCounts{}
	met.NewGaugeSetFunc(roleLaneArrivalsMetric, "Messages the role lane's core subscription handed this listener since it started, counted before any decode, malformed ones included, by the family of their subject: role for notifications.role.>, other for any other", func() []metrics.GaugeSample {
		return []metrics.GaugeSample{
			{Labels: [][2]string{{"family", "role"}}, Value: counts.roleArrivals.Load()},
			{Labels: [][2]string{{"family", "other"}}, Value: counts.otherArrivals.Load()},
		}
	})
	met.NewGaugeSetFunc(roleTakeoverReadsMetric, "Stored takeover and handover records this listener's takeover passes and successor reads reached since it started, finished ones answered from its cache and undecodable ones included", func() []metrics.GaugeSample {
		return []metrics.GaugeSample{{Value: counts.takeoverReads.Load()}}
	})
	met.NewGaugeSetFunc(rolePublishAttemptsMetric, "Bus publish attempts this listener made since it started, refused ones included, by the family of the subject each went out on: role for notifications.role.>, takeover for notifications.envoy.takeover.>, handover records included", func() []metrics.GaugeSample {
		return []metrics.GaugeSample{
			{Labels: [][2]string{{"family", "role"}}, Value: counts.rolePublishAttempts.Load()},
			{Labels: [][2]string{{"family", "takeover"}}, Value: counts.takeoverPublishAttempts.Load()},
		}
	})
	met.NewGaugeSetFunc(roleExceptionPublishAttemptsMetric, "Bus publish attempts this listener made since it started on notifications.envoy.exceptions.notifications.role.>, a role lane's delivery or refusal exceptions, refused ones included", func() []metrics.GaugeSample {
		return []metrics.GaugeSample{{Value: counts.exceptionPublishAttempts.Load()}}
	})
	return counts
}

// laneArrival counts one message the role lane handed the listener on subject.
func (c *roleRetirementCounts) laneArrival(subject string) {
	if c == nil {
		return
	}
	if strings.HasPrefix(subject, contracts.RoleTopicPrefix) {
		c.roleArrivals.Add(1)
		return
	}
	c.otherArrivals.Add(1)
}

// takeoverRead counts records stored records that one read of the takeover lane reached.
func (c *roleRetirementCounts) takeoverRead(records int) {
	if c == nil {
		return
	}
	c.takeoverReads.Add(int64(records))
}

// publishAttempt counts one bus publish attempt of the listener's on subject, the subject it goes
// out on (bus.WithPublishAttempt), not the topic its envelope names: a forward of a role message to
// its holder's agent subject, or a copy kept on the role's kept lane, is no attempt on the role lane.
// A subject of no counted family counts nothing.
func (c *roleRetirementCounts) publishAttempt(subject string) {
	if c == nil {
		return
	}
	switch {
	case strings.HasPrefix(subject, bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix):
		c.exceptionPublishAttempts.Add(1)
	case strings.HasPrefix(subject, contracts.RoleTopicPrefix):
		c.rolePublishAttempts.Add(1)
	case strings.HasPrefix(subject, bus.TakeoverSubjectPrefix):
		c.takeoverPublishAttempts.Add(1)
	}
}
