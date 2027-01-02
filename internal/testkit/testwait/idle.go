package testwait

import (
	"testing"
	"testing/synctest"
	"time"

	shared "github.com/cybermonklabs/legion/packages/envoy/testwait"
)

func Idle(t testing.TB, d time.Duration, why string) {
	t.Helper()
	requireWhy(t, "Idle", why, "which timer of the code's own its span outlasts, and why")
	synctest.Wait()
	synctest.Sleep(d)
}

// Bubble runs f in a testing/synctest bubble whose deadline is all the time its target was given
// (testwait.OuterBudget), or -test.timeout in a plain go test, after the bubble starts, on the bubble's
// clock. Neither the binary's setup nor its earlier tests shorten it, so they decide no wait in the
// bubble. That clock moves only while every goroutine in the bubble is durably blocked. One blocked
// outside it, such as in a network read, stops it, and then the binary's real deadline ends the bubble.
func Bubble(t *testing.T, f func(t testing.TB)) {
	t.Helper()
	span, bounded := bubbleSpan()
	synctest.Test(t, func(t *testing.T) {
		deadline := time.Now().Add(span)
		f(bubbled{T: t, deadline: deadline, giveUp: deadline.Add(-marginOf(span, bounded)), bounded: bounded})
	})
}

func bubbleSpan() (time.Duration, bool) {
	if budget, set := shared.OuterBudget(); set {
		return budget, true
	}
	return timeoutFlag()
}

type bubbled struct {
	*testing.T
	deadline time.Time
	giveUp   time.Time
	bounded  bool
}

func (b bubbled) Deadline() (time.Time, bool) { return b.deadline, b.bounded }
