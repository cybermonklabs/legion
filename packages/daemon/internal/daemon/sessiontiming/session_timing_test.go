package sessiontiming

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/sessiontiming"
)

const refreshesBeforeExpiry = 3

type sessionTiming struct {
	interval   time.Duration
	liveWindow time.Duration
	attempts   int
	timeout    time.Duration
	retryDelay time.Duration
}

func (s sessionTiming) callBudget() time.Duration {
	return time.Duration(s.attempts)*s.timeout + time.Duration(s.attempts-1)*s.retryDelay
}

func (s sessionTiming) renewalWindow() time.Duration {
	return refreshesBeforeExpiry*s.interval + s.callBudget()
}

func sessionTimingProblems(s sessionTiming) []string {
	var problems []string
	if renewal := s.renewalWindow(); renewal >= s.liveWindow {
		problems = append(problems, fmt.Sprintf(
			"the renewal window is %s (%d refreshes of %s, plus one listener call of %s), which is not strictly inside the live window %s",
			millis(renewal), refreshesBeforeExpiry, millis(s.interval), millis(s.callBudget()), millis(s.liveWindow),
		))
	}
	return problems
}

func millis(d time.Duration) string {
	digits := strconv.FormatInt(int64(d/time.Millisecond), 10)
	var grouped strings.Builder
	for i, digit := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			grouped.WriteByte(',')
		}
		grouped.WriteRune(digit)
	}
	return grouped.String() + " ms"
}

func TestDAEMONTESTTheSessionTimingRuleHoldsAtTheValuesTheBuildUses(t *testing.T) {
	t.Parallel()
	build := sessionTiming{
		interval:   sessiontiming.Heartbeat,
		liveWindow: sessiontiming.LiveWindow,
		attempts:   sessiontiming.CallAttempts,
		timeout:    sessiontiming.CallTimeout,
		retryDelay: sessiontiming.CallRetryDelay,
	}
	for _, problem := range sessionTimingProblems(build) {
		t.Error(problem)
	}

	if t.Failed() {
		return
	}

	t.Logf("refresh interval %s (sessiontiming.Heartbeat)", millis(build.interval))
	t.Logf("live window %s (sessiontiming.LiveWindow)", millis(build.liveWindow))
	t.Logf("claim stale window %s (sessiontiming.ClaimStale)", millis(sessiontiming.ClaimStale))
	t.Logf("one listener call: %d attempts (sessiontiming.CallAttempts) of %s (sessiontiming.CallTimeout), at most %s between them (sessiontiming.CallRetryDelay)",
		build.attempts, millis(build.timeout), millis(build.retryDelay))
	t.Logf("call budget %s = %d * %s + %d * %s",
		millis(build.callBudget()), build.attempts, millis(build.timeout), build.attempts-1, millis(build.retryDelay))
	t.Logf("renewal window %s = %d * %s + %s, strictly inside the live window %s",
		millis(build.renewalWindow()), refreshesBeforeExpiry, millis(build.interval), millis(build.callBudget()), millis(build.liveWindow))
}
