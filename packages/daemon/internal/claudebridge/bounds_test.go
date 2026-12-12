package claudebridge

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

func TestBridgeStopBoundsKeepProductTimersWithoutADeadline(t *testing.T) {
	programbound.SetDeadline(time.Time{})
	for _, term := range bridgeStopBounds() {
		t.Run(term.name, func(t *testing.T) {
			if got := programbound.Of(term.bound); got != term.product {
				t.Errorf("the stop bound is %s with no deadline, want the product's %s", got, term.product)
			}
		})
	}
}

func TestBridgeStopBoundsUseTheProgramDeadline(t *testing.T) {
	end := time.Now().Add(time.Hour)
	programbound.SetDeadline(end)
	t.Cleanup(func() { programbound.SetDeadline(time.Time{}) })
	for _, term := range bridgeStopBounds() {
		t.Run(term.name, func(t *testing.T) {
			most := time.Until(end) - programbound.Margin
			got := programbound.Of(term.bound)
			least := time.Until(end) - programbound.Margin
			if got < least || got > most {
				t.Errorf("the stop bound is %s, want the deadline's remaining share between %s and %s", got, least, most)
			}
		})
	}
}

func TestBridgeStopBoundsKeepATestOverride(t *testing.T) {
	programbound.SetDeadline(time.Now().Add(time.Hour))
	t.Cleanup(func() { programbound.SetDeadline(time.Time{}) })
	for _, term := range bridgeStopBounds() {
		t.Run(term.name, func(t *testing.T) {
			previous := *term.bound
			t.Cleanup(func() { *term.bound = previous })
			*term.bound = time.Nanosecond
			if got := programbound.Of(term.bound); got != time.Nanosecond {
				t.Errorf("the stop bound is %s, want the test's 1ns override", got)
			}
		})
	}
}

func bridgeStopBounds() []struct {
	name    string
	bound   *time.Duration
	product time.Duration
} {
	return []struct {
		name    string
		bound   *time.Duration
		product time.Duration
	}{
		{"grace", &graceBound, Grace},
		{"drain", &drainTimeoutBound, drainTimeout},
		{"inbox flush", &inboxFlushTimeoutBound, inboxFlushTimeout},
		{"shim flush", &flushTimeoutBound, flushTimeout},
	}
}
